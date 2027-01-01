import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import type { ReactElement } from "react";
import type * as wfe from "@/shared/wfe";
import type { ConnectionForm, CredentialKind } from "@/web/areas/data/model";
import { restDefinition } from "../../mock/routes/data-sources";

// The setup guides as they render: every link to a vendor's page opens in a
// new tab that can't reach this one, steps link the exact page (filled in from
// the form where its address takes the customer's own project, region or
// ID), and each guide's copy says what the vendor and Helix need today.

afterEach(() => vi.unstubAllEnvs());
// The first import of the guides transforms their whole module graph, which
// takes seconds while the full suite runs. Done once here, outside any case's
// timeout, each case's fresh load (`vi.resetModules()`) runs it warm.
beforeAll(
  () =>
    Promise.all([
      import("react-dom/server"),
      import("@/web/areas/data/connection-guides"),
      import("@/web/areas/data/gateway-source"),
      import("@/web/areas/data/connection-s3"),
      import("@/web/areas/data/connection-redshift"),
    ]),
  60_000,
);

// The form of a kind: its own variant, or the database form it shares.
type FormOf<K extends CredentialKind> = ConnectionForm extends infer F
  ? F extends { kind: infer FK }
    ? K extends FK
      ? F
      : never
    : never
  : never;

async function load() {
  vi.resetModules();
  vi.stubEnv("NEXT_PUBLIC_HELIX_EGRESS_IPS", "192.0.2.10");
  vi.stubEnv("NEXT_PUBLIC_HELIX_EVENTS_URL", "https://ingest.example.com");
  const { createElement } = await import("react");
  const { renderToStaticMarkup } = await import("react-dom/server");
  const { QueryClient, QueryClientProvider } = await import(
    "@tanstack/react-query"
  );
  const { WorkspaceContext } = await import("@/web/ui");
  const guides = await import("@/web/areas/data/connection-guides");
  const model = await import("@/web/areas/data/model");
  const { isSignInKind } = await import("@/web/areas/data/sign-ins");
  const { GatewaySetup } = await import("@/web/areas/data/gateway-source");
  const { S3Fields } = await import("@/web/areas/data/connection-s3");
  const { RedshiftFields } = await import(
    "@/web/areas/data/connection-redshift"
  );
  const html = (el: ReactElement) =>
    renderToStaticMarkup(
      createElement(
        QueryClientProvider,
        { client: new QueryClient() },
        createElement(
          WorkspaceContext.Provider,
          {
            value: {
              id: "ws_1",
              slug: "acme",
              name: "Acme",
              role: "owner",
              user: { id: "usr_1", name: "Ada", email: "ada@example.com" },
              onboarding: false,
              grantee: false,
              granted: [],
              partial: [],
              workflows: true,
              notify: () => {},
            },
          },
          el,
        ),
      ),
    );
  const guide = (
    form: ConnectionForm,
    provider?: Parameters<typeof guides.ConnectionGuide>[0]["provider"],
    engine?: string,
  ) => html(createElement(guides.ConnectionGuide, { form, provider, engine }));
  const form = <K extends CredentialKind>(
    kind: K,
    patch: Partial<FormOf<K>> = {},
  ) => ({ ...model.emptyForm(kind), ...patch }) as FormOf<K>;
  return {
    createElement,
    html,
    guide,
    form,
    guides,
    model,
    signInKinds: model.KINDS.filter(isSignInKind),
    GatewaySetup,
    S3Fields,
    RedshiftFields,
  };
}

// Every <a> in the markup, with its attributes.
const links = (markup: string) =>
  [...markup.matchAll(/<a ([^>]*)>(.*?)<\/a>/g)].map(([, attrs, text]) => ({
    href: /href="([^"]*)"/.exec(attrs!)?.[1]?.replace(/&amp;/g, "&") ?? "",
    target: /target="([^"]*)"/.exec(attrs!)?.[1],
    rel: /rel="([^"]*)"/.exec(attrs!)?.[1],
    text: text!.replace(/<[^>]+>/g, ""),
  }));
const hrefs = (markup: string) => links(markup).map((l) => l.href);
// The markup's text, entities decoded, tags dropped.
const text = (markup: string) =>
  markup
    .replace(/<[^>]+>/g, "")
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&amp;/g, "&");

describe("every guide's links", () => {
  it("open in a new tab with noopener noreferrer, to an https page", async () => {
    const t = await load();
    const pages: string[] = [];
    for (const kind of t.model.KINDS)
      if (kind !== "events" && kind !== "clay" && kind !== "sharepoint_server")
        pages.push(t.guide(t.model.emptyForm(kind)));
    for (const provider of Object.keys(
      t.model.DATABASE_PROVIDERS,
    ) as (keyof typeof t.model.DATABASE_PROVIDERS)[])
      for (const kind of t.model.DATABASE_PROVIDERS[provider].kinds)
        for (const cdc of [false, true])
          pages.push(t.guide(t.form(kind, { cdc }), provider));
    for (const kind of t.signInKinds)
      pages.push(
        t.html(
          t.createElement(t.guides.SignInGuide, {
            kind,
            installUrl:
              "https://github.com/apps/helix-foundry/installations/new",
          }),
        ),
      );
    pages.push(
      t.html(t.createElement(t.guides.TeamsGuide, { clientId: "" })),
      t.guide(
        t.form("microsoft365", { sites: "contoso.sharepoint.com/sites/x" }),
      ),
      t.guide(t.form("postgres", { cdc: true })),
      t.guide(t.form("mysql", { cdc: true })),
      t.guide(t.form("mysql", { cdc: true }), "planetscale"),
      t.guide(t.form("postgres", { cdc: true }), "planetscale", "postgres"),
      t.guide(t.form("postgres", { cdc: true }), "planetscale", "neki"),
      t.guide(t.form("sqlserver", { host: "acme.database.windows.net" })),
      // The steps a typed value fills in or picks.
      t.guide(
        t.form("salesforce", { myDomain: "https://acme.my.salesforce.com" }),
      ),
      t.guide(t.form("atlassian", { site: "acme" })),
      t.guide(t.form("bigquery", { project: "acme-data" })),
      ...[
        "acme.c7tj4example.eu-west-2.rds.amazonaws.com",
        "acme.proxy-c7tj4example.eu-west-2.rds.amazonaws.com",
        "acme-mi.public.1a2b3c4d5e6f.database.windows.net",
      ].map((host) => t.guide(t.form("sqlserver", { host }))),
      ...(
        [
          ["postgres", "acme.postgres.database.azure.com"],
          ["mysql", "acme.mysql.database.azure.com"],
        ] as const
      ).map(([kind, host]) =>
        t.guide(t.form(kind, { host }), t.model.detectProvider(host)),
      ),
    );
    const all = pages.flatMap(links);
    expect(all.length).toBeGreaterThan(100);
    for (const l of all) {
      expect(l, l.href).toMatchObject({
        target: "_blank",
        rel: "noopener noreferrer",
      });
      expect(l.href, l.text).toMatch(/^https:\/\/[^\s<>]+$/);
    }
  });
});

describe("SaaS guides", () => {
  it("Stripe names every permission a sync reads, by its id", async () => {
    const t = await load();
    const out = text(t.guide(t.form("stripe")));
    for (const id of [
      "customer_read",
      "product_read",
      "plan_read",
      "coupon_read",
      "promotion_code_read",
      "subscription_read",
      "invoice_read",
      "charge_read",
      "payment_intent_read",
      "dispute_read",
      "payout_read",
      "balance_read",
      "event_read",
    ])
      expect(out).toContain(id);
  });

  it("PostHog asks for the group scope, which only names groups' types", async () => {
    const t = await load();
    const out = text(t.guide(t.form("posthog")));
    expect(out).toContain("group:read");
    expect(out).toContain(
      "Without Group, groups are read but their types show as group_0, group_1",
    );
    expect(out).not.toContain("groups aren’t read");
  });

  it("GitHub opens a filled-in fine-grained token for a year, and says SSO's step", async () => {
    const t = await load();
    const markup = t.guide(t.form("github", { repos: "acme/api\nacme/web" }));
    const token = new URL(
      hrefs(markup).find((h) => h.includes("personal-access-tokens/new"))!,
    );
    expect(Object.fromEntries(token.searchParams)).toMatchObject({
      target_name: "acme",
      expires_in: "366",
      issues: "read",
      pull_requests: "read",
    });
    expect(hrefs(markup)).toContain(
      "https://docs.github.com/en/enterprise-cloud@latest/authentication/authenticating-with-single-sign-on/authorizing-a-personal-access-token-for-use-with-single-sign-on",
    );
    expect(text(markup)).toContain("GitHub’s default is 30");
    // With no repository yet, the token names no owner.
    const blank = new URL(
      hrefs(t.guide(t.form("github"))).find((h) =>
        h.includes("personal-access-tokens/new"),
      )!,
    );
    expect(blank.searchParams.has("target_name")).toBe(false);
  });

  it("Linear says the key's access and where admins allow member keys", async () => {
    const t = await load();
    const markup = t.guide(t.form("linear"));
    expect(text(markup)).toContain("Member API keys");
    expect(text(markup)).toContain("Read");
    expect(hrefs(markup)).toContain("https://linear.app/docs/api-and-webhooks");
  });

  it("Databuddy links its API keys", async () => {
    const t = await load();
    expect(hrefs(t.guide(t.form("databuddy")))).toContain(
      "https://app.databuddy.cc/organizations/settings#api-keys",
    );
  });

  it("HubSpot offers a service key, not a new private app", async () => {
    const t = await load();
    const markup = t.guide(t.form("hubspot"));
    expect(hrefs(markup).some((h) => h.includes("private-apps"))).toBe(false);
    expect(hrefs(markup)).toContain(
      "https://developers.hubspot.com/docs/apps/developer-platform/build-apps/authentication/account-service-keys",
    );
    expect(text(markup)).toContain("no longer creates private apps");
  });

  it("Convex says Convex Cloud needs its Pro plan, and links the docs and a read-only deploy key", async () => {
    const t = await load();
    const markup = t.guide(t.form("convex"));
    expect(hrefs(markup)).toEqual([
      "https://docs.convex.dev/production/integrations/streaming-import-export",
      "https://docs.convex.dev/deployment-api/data-sync",
      "https://www.convex.dev/plans",
      "https://dashboard.convex.dev/deployment/settings",
      "https://docs.convex.dev/cli/deploy-key-types",
    ]);
    expect(text(markup)).toContain("Pro plan only");
    expect(text(markup)).toContain("deployment:data:view");
    expect(text(markup)).toContain(".convex.site");
  });

  it("Shopify makes a Dev Dashboard app with every scope a sync reads, and protected customer data", async () => {
    const t = await load();
    const markup = t.guide(t.form("shopify"));
    expect(hrefs(markup)).toEqual([
      "https://dev.shopify.com/dashboard",
      "https://shopify.dev/docs/apps/build/dev-dashboard/get-api-access-tokens",
      "https://shopify.dev/docs/apps/launch/protected-customer-data",
    ]);
    const out = text(markup);
    for (const scope of [
      "read_orders",
      "read_all_orders",
      "read_returns",
      "read_customers",
      "read_products",
      "read_inventory",
      "read_locations",
      "read_discounts",
      "read_inventory_transfers",
      "read_inventory_shipments",
      "read_gift_cards",
      "read_gift_card_transactions",
      "read_shopify_payments_accounts",
      "read_shopify_payments_payouts",
      "read_shopify_payments_disputes",
      "read_shopify_payments_bank_accounts",
    ])
      expect(out).toContain(scope);
    expect(out).toContain("Create app → Start from Dev Dashboard");
    expect(out).toContain("Enable bulk queries");
    expect(out).toContain(
      "Settings → Access requests → Protected customer data",
    );
    // read_all_orders is requested, not added on the version, and its
    // absence reads the last 60 days, keeping older orders read before.
    expect(out).toContain("last 60 days of orders");
    expect(out).toContain("Read all orders");
    expect(out).toContain("Distribution → Custom distribution");
    // The row cap names the local setting, not a number that changes.
    expect(out).toContain("foundry.sync.max_rows_per_table");
    expect(out).not.toContain("10,000,000");
    expect(out).toContain("ShopifyQL");
    // The sales table is a choice of the form under it.
    expect(out).toContain("with Sales ticked below");
  });

  it("Klaviyo asks for a Read-Only private key and says what limits the history and reports", async () => {
    const t = await load();
    const markup = t.guide(t.form("klaviyo"));
    expect(hrefs(markup)).toEqual([
      "https://help.klaviyo.com/hc/en-us/articles/7423954176283",
    ]);
    for (const words of [
      "Settings → API keys",
      "Create Private API Key",
      "Read-Only Key",
      "accounts:read",
      "events:read",
      "2023-06-01",
      "225",
    ])
      expect(text(markup)).toContain(words);
  });

  it("Meta Ads makes a system user's ads_read token that never expires, and says what Meta serves", async () => {
    const t = await load();
    const markup = t.guide(t.form("meta_ads"));
    expect(hrefs(markup)).toEqual([
      "https://developers.facebook.com/docs/marketing-api/system-users/overview",
      "https://business.facebook.com/settings/system-users",
    ]);
    for (const words of [
      "Users › System users",
      "View performance",
      "Generate new token",
      "Never",
      "ads_read",
      "37 months",
      "last 30 days",
    ])
      expect(text(markup)).toContain(words);
  });

  it("Google Ads needs no developer token, and words each credential's steps", async () => {
    const t = await load();
    const key = t.guide(t.form("google_ads"));
    expect(hrefs(key)).toEqual([
      "https://console.cloud.google.com/apis/library/googleads.googleapis.com",
      "https://console.cloud.google.com/iam-admin/serviceaccounts/create",
      "https://ads.google.com/aw/accountaccess/users",
    ]);
    expect(text(key)).toContain("no developer token");
    expect(text(key)).toContain("Explorer access");
    expect(text(key)).toContain("37 months");
    expect(text(key)).toContain("the service account’s email");
    const oauth = t.guide(t.form("google_ads", { auth: "oauth" }));
    expect(hrefs(oauth)).toContain(
      "https://developers.google.com/oauthplayground",
    );
    expect(text(oauth)).toContain("https://www.googleapis.com/auth/adwords");
    expect(text(oauth)).toContain("Publish app");
    expect(text(oauth)).toContain("session length");
    expect(text(oauth)).toContain("the Google account you authorized");
  });

  it("Microsoft Ads says when a new refresh token is due", async () => {
    const t = await load();
    const guide = text(t.guide(t.form("microsoft_ads")));
    for (const words of [
      "Foundry renews the refresh token at every sync",
      "if no sync runs for about 90 days",
      "Edit connection with the client secret and developer token",
    ])
      expect(guide).toContain(words);
  });

  it("Triple Whale says where to make a key and find the shop ID, that keys expire, and what each model's revenue is", async () => {
    const t = await load();
    const markup = t.guide(t.form("triple_whale"));
    expect(hrefs(markup)).toEqual([
      "https://triplewhale.readme.io/reference/creating-and-managing-triple-whale-api-keys",
    ]);
    for (const words of [
      "Data → APIs",
      "Generate API Key",
      "leave out Customer PII: Read",
      "expires after 90 days",
      "syncs pause until you paste a new one",
      "after shop-id=. It looks like example.myshopify.com",
      "never add them together",
      "Within one of the first three, add up attributed_revenue",
      "repeats the whole order on every row, as full_order_revenue",
      "A year of history",
      "at most 2,000,000",
    ])
      expect(text(markup)).toContain(words);
  });

  it("sevdesk asks for an administrator's token, and says the API has no BWA", async () => {
    const t = await load();
    const markup = t.guide(t.form("sevdesk"));
    expect(hrefs(markup)).toEqual([
      "https://intercom.help/sevdesk/de/articles/9374668-sevdesk-api",
    ]);
    expect(text(markup)).toContain("Erweiterungen → API");
    expect(text(markup)).toContain("Einstellungen → Benutzer");
    expect(text(markup)).toContain("an administrator’s");
    expect(text(markup)).toContain("Buchhaltung Pro tariff or higher");
    expect(text(markup)).toContain("syncs ask sevdesk for nothing else");
    expect(text(markup)).toContain("no BWA, SuSa or EÜR");
    expect(text(markup)).toContain("never runs its DATEV export");
    // Tax rules resolve by id, through a position's voucher.
    expect(text(markup)).toContain(
      "a voucher position reaches its rule through its voucher, never by the rule’s name",
    );
  });

  it("DealHub asks an administrator for a token on the instance's host, and says what a sync reads", async () => {
    const t = await load();
    const markup = t.guide(t.form("dealhub"));
    expect(hrefs(markup)).toEqual([
      "https://developers.dealhub.io/docs/version-api-overview",
    ]);
    expect(text(markup)).toContain(
      "Control Panel → System Settings → API Settings",
    );
    expect(text(markup)).toContain("DealHub shows the secret only once");
    expect(text(markup)).toContain("service-us2.dealhub.io");
    expect(text(markup)).toContain("service-eu2.dealhub.io");
    expect(text(markup)).toContain("at most once a day");
    expect(text(markup)).toContain("10,050 quotes");
    expect(text(markup)).toContain("phone numbers and addresses are left out");
  });

  it("REST API shows a definition that works and links the guide to the rest", async () => {
    const t = await load();
    const markup = t.guide(t.form("rest"));
    expect(hrefs(markup)).toEqual([
      "https://github.com/helixdb/helix-foundry/blob/main/docs/rest-connector.md",
    ]);
    const example = text(markup).match(/\{\s*"url"[\s\S]*\n\}/)?.[0] || "";
    expect(restDefinition(example)).toMatchObject({
      root: { name: "tickets" },
      child: { name: "messages" },
    });
    expect(text(markup)).toContain("never in the definition");
    expect(text(markup)).toContain("at most once an hour");
  });

  it("Apollo asks for a scoped key ticking exactly the endpoints it reads, none that spends credits", async () => {
    const t = await load();
    const markup = t.guide(t.form("apollo"));
    expect(hrefs(markup)).toEqual([
      "https://developer.apollo.io/#/keys",
      "https://docs.apollo.io/docs/create-api-key",
    ]);
    expect(text(markup)).toContain("leave Set as master key off");
    for (const scope of [
      "api/v1/users/api_profile",
      "api/v1/contacts/search",
      "api/v1/accounts/search",
      "deals/api/v1/opportunities/search",
      "deals/api/v1/opportunity_stages/index",
      "api/v1/contact_stages/index",
      "api/v1/account_stages/index",
      "api/v1/labels/index",
      "api/v1/users/search",
      "api/v1/emailer_campaigns/search",
      "api/v1/emailer_messages/search",
      "api/v1/tasks/search",
      "api/v1/typed_custom_fields/index",
    ])
      expect(text(markup)).toContain(scope);
    expect(text(markup)).not.toMatch(
      /people\/match|email_accounts|conversations/,
    );
    expect(text(markup)).toContain("spends no credits");
    expect(text(markup)).toContain("at most 50,000 records in one search");
  });

  it("eBay lists the scopes its token needs, and the signing key EU and UK sellers need", async () => {
    const t = await load();
    const markup = t.guide(t.form("ebay"));
    expect(hrefs(markup)).toEqual([
      "https://developer.ebay.com/my/keys",
      "https://developer.ebay.com/marketplace-account-deletion",
      "https://developer.ebay.com/api-docs/static/oauth-authorization-code-grant.html",
      "https://developer.ebay.com/api-docs/developer/key-management/overview.html",
    ]);
    for (const scope of [
      "commerce.identity.readonly",
      "sell.fulfillment.readonly",
      "sell.payment.dispute",
      "sell.finances",
      "commerce.feedback.readonly",
      "sell.return.read",
      "sell.cancellation.read",
      "sell.inquiry.read",
    ])
      expect(text(markup)).toContain(scope);
    expect(text(markup)).toContain("Production");
    expect(text(markup)).toContain("User Tokens");
    expect(text(markup)).toContain("the EU or the UK");
    expect(text(markup)).toContain("18 months");
  });

  // eBay's User Tokens page shows an access token alone: the refresh token
  // comes from the authorization code grant.
  it("eBay gives the consent address and the exchange its refresh token comes from", async () => {
    const t = await load();
    // The address and the command to copy, each whole.
    const blocks = (clientId: string) =>
      t
        .guide({ ...t.form("ebay"), clientId })
        .match(/<pre>[^<]*<\/pre>/g)!
        .map(text);
    const [address, command] = blocks(" Acme-Foundry-PRD-0a1b ");
    expect(address).toMatch(/^https:\/\/auth\.ebay\.com\/oauth2\/authorize\?/);
    const consent = new URL(address!).searchParams;
    expect(consent.get("client_id")).toBe("Acme-Foundry-PRD-0a1b");
    expect(consent.get("response_type")).toBe("code");
    expect(consent.get("scope")!.split(" ")).toEqual(
      [
        "commerce.identity.readonly",
        "sell.fulfillment.readonly",
        "sell.payment.dispute",
        "sell.finances",
        "commerce.feedback.readonly",
        "sell.return.read",
        "sell.cancellation.read",
        "sell.inquiry.read",
      ].map((s) => `https://api.ebay.com/oauth/api_scope/${s}`),
    );
    expect(command).toBe(
      "curl https://api.ebay.com/identity/v1/oauth2/token -u 'Acme-Foundry-PRD-0a1b' -d grant_type=authorization_code -d redirect_uri=YOUR_RUNAME -d 'code=THE_CODE'",
    );
    expect(text(t.guide(t.form("ebay")))).toContain(
      "lasts two hours and isn’t the one to enter",
    );
    // The guide shows over the form's fields.
    expect(text(t.guide(t.form("ebay")))).not.toContain("above");
    // Text that is no App ID never reaches the command.
    for (const block of blocks("x' ; echo '")) {
      expect(block).not.toContain("echo");
      expect(block).toContain("YOUR_APP_ID");
    }
  });

  it("Granola offers a workspace key first, linking both keys' pages", async () => {
    const t = await load();
    const markup = t.guide(t.form("granola"));
    expect(hrefs(markup)).toEqual(
      expect.arrayContaining([
        "https://grano.la/app?path=%2Fsettings%2Fintegrations%2Fworkspace-api-keys",
        "https://grano.la/app?path=%2Fsettings%2Fintegrations%2Fapi-keys",
      ]),
    );
    expect(text(markup)).toContain("Workspace API keys");
  });

  it("Slack's app is made from a manifest with the scopes a sync reads", async () => {
    const t = await load();
    const manifest = hrefs(t.guide(t.form("slack"))).find((h) =>
      h.startsWith("https://api.slack.com/apps?new_app=1&manifest_json="),
    )!;
    const json = JSON.parse(
      new URL(manifest).searchParams.get("manifest_json")!,
    ) as { oauth_config: { scopes: { bot: string[] } } };
    expect(json.oauth_config.scopes.bot).toEqual([
      "channels:read",
      "channels:history",
      "groups:read",
      "groups:history",
      "users:read",
      "users:read.email",
    ]);
  });

  it("Notion goes through its developer portal's connections", async () => {
    const t = await load();
    const markup = t.guide(t.form("notion"));
    expect(hrefs(markup)).toContain(
      "https://app.notion.com/developers/connections",
    );
    expect(text(markup)).toContain("User information with email addresses");
  });

  it("Google links the create page, each API and delegation, with the key's client ID", async () => {
    const t = await load();
    const markup = t.guide(
      t.form("google", {
        serviceAccountKey: JSON.stringify({
          type: "service_account",
          client_id: "112233445566778899",
        }),
      }),
    );
    expect(hrefs(markup)).toEqual(
      expect.arrayContaining([
        "https://console.cloud.google.com/projectselector/iam-admin/serviceaccounts/create",
        "https://console.cloud.google.com/flows/enableapi?apiid=drive.googleapis.com",
        "https://console.cloud.google.com/flows/enableapi?apiid=calendar-json.googleapis.com",
        "https://console.cloud.google.com/flows/enableapi?apiid=admin.googleapis.com",
        "https://admin.google.com/ac/owl/domainwidedelegation",
      ]),
    );
    expect(text(markup)).toContain("112233445566778899");
  });

  it("Salesforce opens the org's permission sets once its My Domain is filled in", async () => {
    const t = await load();
    for (const [myDomain, org] of [
      ["https://acme.my.salesforce.com", "https://acme.my.salesforce.com"],
      [
        "https://acme--dev.sandbox.my.salesforce.com/",
        "https://acme--dev.sandbox.my.salesforce.com",
      ],
      ["acme.my.salesforce.com", "https://acme.my.salesforce.com"],
    ] as const)
      expect(
        hrefs(t.guide(t.form("salesforce", { myDomain }))),
        myDomain,
      ).toContain(`${org}/lightning/setup/PermSets/home`);
    // With no My Domain, or another address, the step names the page only.
    for (const myDomain of ["", "https://acme.lightning.force.com"]) {
      const markup = t.guide(t.form("salesforce", { myDomain }));
      expect(hrefs(markup).some((h) => h.includes("/lightning/setup/"))).toBe(
        false,
      );
      expect(text(markup)).toContain("Give the user a permission set with");
      expect(hrefs(markup)).toContain(
        "https://help.salesforce.com/s/articleView?id=xcloud.configure_client_credentials_flow_for_external_client_apps.htm&type=5",
      );
    }
  });

  it("Atlassian links the global permissions, user invite and token policy docs", async () => {
    const t = await load();
    expect(hrefs(t.guide(t.form("atlassian")))).toEqual(
      expect.arrayContaining([
        "https://support.atlassian.com/jira-cloud-administration/docs/view-grant-revoke-global-permissions-in-jira/",
        "https://support.atlassian.com/user-management/docs/invite-a-user/",
        "https://support.atlassian.com/security-and-access-policies/docs/set-api-token-access",
      ]),
    );
  });

  it("Atlassian says where project and space keys are, linking the site's projects", async () => {
    const t = await load();
    const markup = t.guide(t.form("atlassian", { site: "acme" }));
    expect(hrefs(markup)).toContain("https://acme.atlassian.net/jira/projects");
    expect(text(markup)).toContain("ENG in ENG-12");
    expect(text(markup)).toContain("Space settings › Space details");
    // No site yet, or one that isn't a Cloud site: the menu path alone.
    for (const site of ["", "https://acme.example.com"]) {
      const blank = t.guide(t.form("atlassian", { site }));
      expect(hrefs(blank).some((h) => h.includes(".atlassian.net/"))).toBe(
        false,
      );
      expect(text(blank)).toContain("Projects › View all projects");
    }
  });
});

describe("Microsoft guides", () => {
  it("asks for Sites.Selected with a site grant when sites are listed, and Files.Read.All only for OneDrive", async () => {
    const t = await load();
    const all = text(t.guide(t.form("microsoft365")));
    expect(all).toContain("Sites.Read.All");
    expect(all).not.toContain("Files.Read.All");

    const selected = t.guide(
      t.form("microsoft365", {
        sites: "contoso.sharepoint.com/sites/sales",
        clientId: "11111111-2222-3333-4444-555555555555",
      }),
    );
    const out = text(selected);
    expect(out).toContain("Sites.Selected");
    expect(out).toContain("/sites/{site-id}/permissions");
    expect(out).toContain('"id": "11111111-2222-3333-4444-555555555555"');
    expect(hrefs(selected)).toContain(
      "https://learn.microsoft.com/en-us/graph/api/site-post-permissions?view=graph-rest-1.0",
    );

    const onedrive = text(
      t.guide(
        t.form("microsoft365", {
          sites: "contoso.sharepoint.com/sites/sales",
          oneDrive: true,
        }),
      ),
    );
    expect(onedrive).toContain("Files.Read.All");
  });

  it("Teams says when a group owner's consent is blocked", async () => {
    const t = await load();
    const markup = t.html(
      t.createElement(t.guides.TeamsGuide, { clientId: "" }),
    );
    expect(hrefs(markup)).toContain(
      "https://learn.microsoft.com/en-us/microsoftteams/platform/graph-api/rsc/resource-specific-consent",
    );
  });

  it("Power BI links each workspace typed and says to rotate the secret", async () => {
    const t = await load();
    const markup = t.guide(
      t.form("powerbi", {
        workspaces:
          "https://app.powerbi.com/groups/AAAAAAAA-1111-2222-3333-444444444444/list",
      }),
    );
    expect(hrefs(markup)).toContain(
      "https://app.powerbi.com/groups/aaaaaaaa-1111-2222-3333-444444444444/list",
    );
    expect(text(markup)).toContain("Before it expires");
  });

  it("the SharePoint gateway allows Graph's sign-in host and its national clouds", async () => {
    const t = await load();
    const markup = t.html(
      t.createElement(t.GatewaySetup, {
        source: { id: "con_1", name: "SharePoint" } as wfe.Connector,
      }),
    );
    const out = text(markup);
    expect(out).toContain("login.microsoftonline.com");
    expect(out).toContain("graph.microsoft.com");
    expect(out).toContain("login.microsoftonline.us");
    // Its first step says what makes the files the last steps fill in.
    expect(out).toContain(
      "run its init in the gateway’s folder, beside its compose.yaml, where it writes config.json and secrets.env",
    );
    expect(hrefs(markup)).toContain(
      "https://learn.microsoft.com/en-us/graph/deployments",
    );
    for (const l of links(markup))
      expect(l).toMatchObject({ target: "_blank", rel: "noopener noreferrer" });
  });
});

describe("database guides", () => {
  it("PostgreSQL grants later tables too, in the form's schema", async () => {
    const t = await load();
    const out = text(
      t.guide(t.form("postgres", { database: "shop", schema: "sales" })),
    );
    expect(out).toContain(
      'GRANT CONNECT ON DATABASE "shop" TO foundry_readonly;',
    );
    expect(out).toContain(
      'ALTER DEFAULT PRIVILEGES IN SCHEMA "sales" GRANT SELECT ON TABLES TO foundry_readonly;',
    );
    expect(out).not.toContain("CREATE PUBLICATION");
  });

  // Supabase's tables have row-level security, which hides rows from a role
  // it isn't bypassed for; elsewhere the role reads what it is granted.
  it("Supabase's role reads past row-level security", async () => {
    const t = await load();
    const bypass = "ALTER ROLE foundry_readonly WITH BYPASSRLS;";
    expect(text(t.guide(t.form("postgres", {}), "supabase"))).toContain(bypass);
    expect(text(t.guide(t.form("postgres", {})))).not.toContain(bypass);
  });

  it("PostgreSQL's change data capture says the log, the grant and the publication", async () => {
    const t = await load();
    const out = text(
      t.guide(t.form("postgres", { cdc: true, publication: "orders_pub" })),
    );
    expect(out).toContain("wal_level = logical");
    expect(out).toContain("ALTER ROLE foundry_readonly WITH REPLICATION;");
    expect(out).toContain(
      'CREATE PUBLICATION "orders_pub" FOR TABLE "public".orders',
    );
    expect(out).toContain("max_slot_wal_keep_size");
  });

  it("quotes every name as each engine does, reserved words included", async () => {
    const t = await load();
    const pg = text(
      t.guide(
        t.form("postgres", {
          database: "my-app",
          schema: "Sales",
          cdc: true,
          publication: "HelixPub",
        }),
      ),
    );
    expect(pg).toContain(
      'GRANT CONNECT ON DATABASE "my-app" TO foundry_readonly;',
    );
    expect(pg).toContain('GRANT USAGE ON SCHEMA "Sales" TO foundry_readonly;');
    expect(pg).toContain(
      'CREATE PUBLICATION "HelixPub" FOR TABLE "Sales".orders, "Sales".customers;',
    );
    expect(text(t.guide(t.form("postgres", { database: 'a"b' })))).toContain(
      'GRANT CONNECT ON DATABASE "a""b" TO foundry_readonly;',
    );
    expect(
      text(t.guide(t.form("postgres", { database: "my-app" }), "supabase")),
    ).toContain('GRANT CONNECT ON DATABASE "my-app" TO foundry_readonly;');
    expect(text(t.guide(t.form("mysql", { database: "my-app" })))).toContain(
      "GRANT SELECT ON `my-app`.* TO 'foundry'@'%';",
    );
    const ms = text(
      t.guide(
        t.form("sqlserver", {
          host: "sql.example.com",
          database: "my-app",
          schema: "sales]ops",
        }),
      ),
    );
    expect(ms).toContain("USE [my-app];");
    expect(ms).toContain(
      "GRANT SELECT ON SCHEMA::[sales]]ops] TO foundry_readonly;",
    );
    expect(
      text(
        t.guide(
          t.form("sqlserver", {
            host: "acme.database.windows.net",
            schema: "Sales Ops",
          }),
        ),
      ),
    ).toContain("GRANT SELECT ON SCHEMA::[Sales Ops] TO foundry_readonly;");
    expect(
      text(t.guide(t.form("redshift", { schema: "my-schema" }))),
    ).toContain('GRANT USAGE ON SCHEMA "my-schema" TO foundry_reader;');
    // A reserved word is a name too: unquoted, user and order break the SQL.
    const reserved = text(
      t.guide(
        t.form("postgres", {
          database: "order",
          schema: "user",
          cdc: true,
          publication: "order",
        }),
      ),
    );
    expect(reserved).toContain(
      'GRANT CONNECT ON DATABASE "order" TO foundry_readonly;',
    );
    expect(reserved).toContain(
      'GRANT USAGE ON SCHEMA "user" TO foundry_readonly;',
    );
    expect(reserved).toContain(
      'CREATE PUBLICATION "order" FOR TABLE "user".orders, "user".customers;',
    );
    expect(text(t.guide(t.form("mysql", { database: "order" })))).toContain(
      "GRANT SELECT ON `order`.* TO 'foundry'@'%';",
    );
    const ms2 = text(
      t.guide(
        t.form("sqlserver", {
          host: "sql.example.com",
          database: "order",
          schema: "user",
        }),
      ),
    );
    expect(ms2).toContain("USE [order];");
    expect(ms2).toContain(
      "GRANT SELECT ON SCHEMA::[user] TO foundry_readonly;",
    );
    expect(text(t.guide(t.form("redshift", { schema: "user" })))).toContain(
      'GRANT USAGE ON SCHEMA "user" TO foundry_reader;',
    );
  });

  it("MySQL's change data capture grants the binary log", async () => {
    const t = await load();
    expect(text(t.guide(t.form("mysql")))).not.toContain("REPLICATION");
    const out = text(t.guide(t.form("mysql", { cdc: true, database: "shop" })));
    expect(out).toContain("GRANT SELECT ON `shop`.* TO 'foundry'@'%';");
    expect(out).toContain(
      "GRANT REPLICATION SLAVE, REPLICATION CLIENT ON *.* TO 'foundry'@'%';",
    );
    expect(out).toContain("binlog_row_image = FULL");
  });

  it("PlanetScale MySQL makes a Read-only password in Settings, not a user in SQL", async () => {
    const t = await load();
    const markup = t.guide(
      t.form("mysql", { host: "aws.connect.psdb.cloud", cdc: true }),
      "planetscale",
    );
    expect(text(markup)).not.toContain("CREATE USER");
    expect(text(markup)).toContain("Read-only");
    expect(text(markup)).toContain("Generate password");
    expect(text(markup)).toContain("VStream");
    expect(hrefs(markup)).toContain(
      "https://planetscale.com/docs/vitess/security/password-roles",
    );
  });

  it("PlanetScale Postgres makes a pg_read_all_data role, on port 5432, with logical CDC from its Parameters", async () => {
    const t = await load();
    const plain = text(
      t.guide(t.form("postgres", {}), "planetscale", "postgres"),
    );
    expect(plain).toContain("pg_read_all_data");
    expect(plain).toContain("horizon.psdb.cloud");
    expect(plain).toContain("6432 is PgBouncer");
    expect(plain).not.toContain("Replication on");
    expect(plain).not.toContain("CREATE ROLE");
    const cdc = t.guide(
      t.form("postgres", { cdc: true }),
      "planetscale",
      "postgres",
    );
    expect(text(cdc)).toContain("with Replication on");
    expect(text(cdc)).toContain("wal_level");
    expect(text(cdc)).toContain("CREATE PUBLICATION");
    expect(text(cdc)).not.toContain("WITH REPLICATION");
    expect(hrefs(cdc)).toContain(
      "https://planetscale.com/docs/postgres/integrations/logical-cdc",
    );
  });

  it("PlanetScale Neki says it is in preview, keeps the username as shown, and has no CDC yet", async () => {
    const t = await load();
    const neki = text(
      t.guide(t.form("postgres", { cdc: true }), "planetscale", "neki"),
    );
    expect(neki).toContain("Platform Preview");
    expect(neki).toContain("router group");
    expect(neki).toContain("leave change data capture off");
    expect(neki).not.toContain("CREATE PUBLICATION");
  });

  it("Azure SQL Database makes a contained user, with no USE", async () => {
    const t = await load();
    const azure = text(
      t.guide(t.form("sqlserver", { host: "acme.database.windows.net" })),
    );
    expect(azure).toContain(
      "CREATE USER foundry_readonly WITH PASSWORD = 'Choose-a-passw0rd';",
    );
    expect(azure).not.toMatch(/\bUSE /);
    expect(azure).toContain(
      "GRANT SELECT ON SCHEMA::[dbo] TO foundry_readonly;",
    );
    expect(azure).toContain("leave the CA certificate empty");
    expect(azure).not.toContain("give SQL Server one");
    const own = text(
      t.guide(
        t.form("sqlserver", { host: "sql.example.com", database: "sales" }),
      ),
    );
    expect(own).toContain("USE [sales];");
    expect(own).toContain("CREATE LOGIN foundry_readonly");
  });

  it("SQL Server on RDS links the console and its region's CA, not a certificate to install", async () => {
    const t = await load();
    const markup = t.guide(
      t.form("sqlserver", {
        host: "acme.c7tj4example.eu-west-2.rds.amazonaws.com",
      }),
    );
    expect(hrefs(markup)).toEqual(
      expect.arrayContaining([
        "https://console.aws.amazon.com/rds/",
        "https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/SQLServer.Concepts.General.SSL.Using.html",
        "https://truststore.pki.rds.amazonaws.com/eu-west-2/eu-west-2-bundle.pem",
      ]),
    );
    const out = text(markup);
    expect(out).toContain("Type MSSQL and Source Custom");
    expect(out).toContain("your region’s RDS CA bundle");
    expect(out).not.toContain("give SQL Server one");
    // A proxy's certificate is public: the paragraph says it needs none.
    const proxy = text(
      t.guide(
        t.form("sqlserver", {
          host: "acme.proxy-c7tj4example.eu-west-2.rds.amazonaws.com",
        }),
      ),
    );
    expect(proxy).toContain(
      "An RDS Proxy endpoint has a public certificate and needs none.",
    );
  });

  it("a Managed Instance's guide turns its public endpoint on and opens 3342", async () => {
    const t = await load();
    const markup = t.guide(
      t.form("sqlserver", {
        host: "acme-mi.public.1a2b3c4d5e6f.database.windows.net",
      }),
    );
    const out = text(markup);
    expect(out).toContain("Public endpoint (data) to Enable");
    expect(out).toContain("deny_all_inbound");
    expect(out).toContain("leave the CA certificate empty");
    expect(out).not.toContain("give SQL Server one");
    expect(hrefs(markup)).toContain(
      "https://learn.microsoft.com/en-us/azure/azure-sql/managed-instance/public-endpoint-configure",
    );
    // Any other host keeps the one-line hint and its own certificate.
    const own = t.guide(t.form("sqlserver", { host: "sql.example.com" }));
    expect(text(own)).toContain("reached over its public endpoint");
    expect(hrefs(own)).toEqual(
      expect.arrayContaining([
        "https://learn.microsoft.com/en-us/sql/database-engine/configure-windows/configure-sql-server-encryption",
        "https://learn.microsoft.com/en-us/sql/t-sql/statements/alter-database-transact-sql-set-options",
      ]),
    );
  });

  it("SQL Server on RDS or a Managed Instance says its own network steps, not the generic ones", async () => {
    const t = await load();
    const reach = "so the database must accept connections from the internet";
    for (const host of [
      "acme.c7tj4example.eu-west-2.rds.amazonaws.com",
      "acme-mi.public.1a2b3c4d5e6f.database.windows.net",
    ])
      expect(text(t.guide(t.form("sqlserver", { host }))), host).not.toContain(
        reach,
      );
    expect(
      text(t.guide(t.form("sqlserver", { host: "sql.example.com" }))),
    ).toContain(reach);
  });

  it("Supabase's change data capture uses the direct connection, not the pooler", async () => {
    const t = await load();
    const pooled = text(t.guide(t.form("postgres"), "supabase"));
    expect(pooled).toContain("Session pooler");
    const direct = t.guide(t.form("postgres", { cdc: true }), "supabase");
    expect(text(direct)).toContain("Direct connection");
    expect(text(direct)).not.toContain("Session pooler");
    expect(text(direct)).toContain('GRANT CONNECT ON DATABASE "postgres"');
    expect(hrefs(direct)).toContain(
      "https://supabase.com/docs/guides/database/postgres/setup-replication-external",
    );
    expect(hrefs(direct)).toEqual(
      expect.arrayContaining([
        "https://supabase.com/dashboard/project/_/sql/new",
        "https://supabase.com/dashboard/project/_/database/settings",
      ]),
    );
  });

  it("Neon turns logical replication on in its settings", async () => {
    const t = await load();
    const markup = t.guide(t.form("postgres", { cdc: true }), "neon");
    expect(text(markup)).toContain("Logical replication");
    expect(text(markup)).toContain('GRANT CONNECT ON DATABASE "neondb"');
    expect(hrefs(markup)).toEqual(
      expect.arrayContaining([
        "https://neon.com/docs/guides/logical-replication-neon",
        "https://console.neon.tech",
      ]),
    );
  });

  it("RDS sets its parameter for PostgreSQL and the binlog's retention for MySQL", async () => {
    const t = await load();
    const pg = t.guide(t.form("postgres", { cdc: true }), "rds");
    expect(text(pg)).toContain("rds.logical_replication");
    expect(text(pg)).toContain("GRANT rds_replication TO foundry_readonly;");
    const my = text(t.guide(t.form("mysql", { cdc: true }), "rds"));
    expect(my).toContain("binlog retention hours");
    expect(my).toContain("only the writer keeps the log");
    expect(my).not.toContain("either reads the same data");
  });

  it("Cloud SQL sets its flag, or point-in-time recovery, and links its engine's CA docs", async () => {
    const t = await load();
    expect(
      text(t.guide(t.form("postgres", { cdc: true }), "cloudsql")),
    ).toContain("cloudsql.logical_decoding");
    const my = t.guide(t.form("mysql", { cdc: true }), "cloudsql");
    expect(hrefs(my)).toEqual(
      expect.arrayContaining([
        "https://docs.cloud.google.com/sql/docs/mysql/backup-recovery/configure-pitr",
        "https://docs.cloud.google.com/sql/docs/mysql/customer-managed-ca",
        "https://docs.cloud.google.com/sql/docs/mysql/custom-dns-name",
      ]),
    );
  });

  it("Azure Database sets its server parameters", async () => {
    const t = await load();
    expect(
      hrefs(t.guide(t.form("postgres", { cdc: true }), "azure")),
    ).toContain(
      "https://learn.microsoft.com/en-us/azure/postgresql/flexible-server/concepts-logical",
    );
    expect(text(t.guide(t.form("mysql", { cdc: true }), "azure"))).toContain(
      "binlog_expire_logs_seconds",
    );
  });

  it("Azure Database links the portal and its engine's firewall guide", async () => {
    const t = await load();
    expect(hrefs(t.guide(t.form("postgres"), "azure"))).toEqual(
      expect.arrayContaining([
        "https://portal.azure.com/",
        "https://learn.microsoft.com/en-us/azure/postgresql/network/how-to-networking-servers-deployed-public-access-add-firewall-rules",
      ]),
    );
    expect(hrefs(t.guide(t.form("mysql"), "azure"))).toEqual(
      expect.arrayContaining([
        "https://portal.azure.com/",
        "https://learn.microsoft.com/en-us/azure/mysql/security/security-how-to-manage-firewall-portal",
      ]),
    );
  });

  it("MongoDB says change streams are Max's, and links Atlas's pages", async () => {
    const t = await load();
    const markup = t.guide(t.form("mongodb"));
    expect(text(markup)).toContain("On Foundry Max");
    expect(text(markup)).toContain("On Pro");
    expect(
      hrefs(markup).filter((h) =>
        h.startsWith("https://cloud.mongodb.com/go?l="),
      ),
    ).toHaveLength(3);
    // A string of your own that names a database signs in there unless it
    // says authSource=admin.
    expect(text(markup)).toContain(
      "add authSource=admin to a string that names a database",
    );
    expect(hrefs(markup)).toContain(
      "https://www.mongodb.com/docs/manual/reference/connection-string-options/#mongodb-urioption-urioption.authSource",
    );
  });

  it("MongoDB's local guide names no plan: its one plan reads change streams", async () => {
    vi.stubEnv("NEXT_PUBLIC_FOUNDRY_MODE", "local");
    const t = await load();
    const out = text(t.guide(t.form("mongodb")));
    expect(out).toContain(
      "On a replica set or sharded cluster, as Atlas always is, syncs read only what changed through change streams",
    );
    expect(out).toContain("On a standalone server, which has none");
    expect(out).not.toContain("Foundry Max");
    expect(out).not.toContain("On Pro");
  });

  it("Snowflake grants dynamic and Iceberg tables, and says where the account is", async () => {
    const t = await load();
    const out = text(t.guide(t.form("snowflake")));
    expect(out).toContain(
      "GRANT SELECT ON FUTURE DYNAMIC TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;",
    );
    expect(out).toContain(
      "GRANT SELECT ON ALL ICEBERG TABLES IN DATABASE ANALYTICS TO ROLE FOUNDRY_READER;",
    );
    expect(out).toContain("View account details");
    // Hosted, with addresses to allow, it says where network policies are.
    expect(out).toContain("Governance & security › Network policies");
  });

  it("Oracle grants READ, not SELECT", async () => {
    const t = await load();
    const out = text(t.guide(t.form("oracle")));
    expect(out).toContain("GRANT READ ANY TABLE ON SCHEMA app TO foundry;");
    expect(out).toContain(`'GRANT READ ON APP."'`);
    expect(out).not.toContain("GRANT SELECT");
  });

  it("SAP HANA grants an HDI container's schema through its API, and says the cursor's time", async () => {
    const t = await load();
    const out = text(t.guide(t.form("sap_hana")));
    expect(out).toContain("GRANT_CONTAINER_SCHEMA_PRIVILEGES");
    expect(out).toContain("in the server’s time or UTC");
  });

  it("SAP HANA links Cloud Central's help, and hosted, its allowed addresses", async () => {
    const central =
      "https://help.sap.com/docs/HANA_CLOUD/9ae9104a46f74a6583ce5182e7fb20cb/98793b872315442c906080aebcf0bb44.html";
    const connections =
      "https://help.sap.com/docs/HANA_CLOUD/9ae9104a46f74a6583ce5182e7fb20cb/0610e4440c7643b48d869a6376ccaecd.html";
    const hosted = await load();
    const markup = hosted.guide(hosted.form("sap_hana"));
    expect(links(markup)).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          href: central,
          text: "SAP HANA Cloud Central",
        }),
        expect.objectContaining({ href: connections, text: "SAP’s guide" }),
      ]),
    );
    // A local build reaches the instance from this computer instead.
    vi.stubEnv("NEXT_PUBLIC_FOUNDRY_MODE", "local");
    const local = await load();
    const own = hrefs(local.guide(local.form("sap_hana")));
    expect(own).toContain(central);
    expect(own).not.toContain(connections);
  });

  it("BigQuery's links open the project, and name both key policies", async () => {
    const t = await load();
    const markup = t.guide(
      t.form("bigquery", {
        serviceAccountKey: JSON.stringify({ project_id: "acme-data" }),
      }),
    );
    expect(hrefs(markup)).toEqual(
      expect.arrayContaining([
        "https://console.cloud.google.com/iam-admin/serviceaccounts/create?project=acme-data",
        "https://console.cloud.google.com/bigquery?project=acme-data",
        "https://console.cloud.google.com/iam-admin/serviceaccounts?project=acme-data",
        "https://console.cloud.google.com/iam-admin/orgpolicies?project=acme-data",
        "https://console.cloud.google.com/apis/library/bigquery.googleapis.com?project=acme-data",
      ]),
    );
    // Organizations from 2024 enforce the legacy constraint, later ones the
    // managed one.
    expect(text(markup)).toContain(
      "iam.disableServiceAccountKeyCreation or iam.managed.disableServiceAccountKeyCreation policy",
    );
    // A project typed wins over the key's.
    expect(hrefs(t.guide(t.form("bigquery", { project: "other" })))).toContain(
      "https://console.cloud.google.com/bigquery?project=other",
    );
  });

  it("ClickHouse links its console and IP filters", async () => {
    const t = await load();
    expect(hrefs(t.guide(t.form("clickhouse")))).toEqual(
      expect.arrayContaining([
        "https://console.clickhouse.cloud",
        "https://clickhouse.com/docs/cloud/security/setting-ip-filters",
      ]),
    );
  });

  it("Redshift says a cursor holds UTC and links the region's query editor", async () => {
    const t = await load();
    const markup = t.guide(
      t.form("redshift", {
        host: "acme.c7tj4example.eu-west-2.redshift.amazonaws.com",
      }),
    );
    expect(text(markup)).toContain("must hold UTC");
    expect(hrefs(markup)).toContain(
      "https://eu-west-2.console.aws.amazon.com/sqlworkbench/home",
    );
  });

  it("Databricks grants each catalog the form names", async () => {
    const t = await load();
    const out = text(
      t.guide(t.form("databricks", { catalogs: "sales, `ops`\nsales" })),
    );
    expect(out).toContain("GRANT SELECT ON CATALOG `sales` TO");
    expect(out).toContain("GRANT USE CATALOG ON CATALOG `ops` TO");
    expect(out).not.toContain("CATALOG `main`");
    expect(out.match(/GRANT SELECT ON CATALOG `sales`/g)).toHaveLength(1);
    expect(text(t.guide(t.form("databricks")))).toContain(
      "GRANT SELECT ON CATALOG `main` TO",
    );
    // Each step links Databricks' page for it: a service principal's two
    // steps, or a token's one, then the warehouse's and the grants'.
    for (const [auth, steps] of [
      ["oauth", 4],
      ["token", 3],
    ] as const)
      expect(
        hrefs(t.guide(t.form("databricks", { auth }))).filter((h) =>
          h.startsWith("https://docs.databricks.com/"),
        ),
      ).toHaveLength(steps);
  });

  it("each cursor guide says deletes are found at the next full read, a day or more after the last", async () => {
    const t = await load();
    for (const form of [
      t.form("snowflake"),
      t.form("oracle"),
      t.form("redshift"),
      t.form("databricks"),
      t.form("sap_hana"),
      t.form("bigquery"),
      t.form("clickhouse"),
      t.form("sqlserver", { host: "sql.example.com" }),
      t.form("mongodb"),
    ])
      expect(text(t.guide(form)), form.kind).toMatch(
        /found when Helix next reads (the table|it|the collection) in full, a day or more after it last did/,
      );
  });

  it("S3 says which tables read only new files, its limits and archived files", async () => {
    const t = await load();
    const out = text(t.guide(t.form("s3")));
    expect(out).not.toContain("every sync reads them all again");
    expect(out).toContain("reads only its new files");
    expect(out).toContain(
      "10,000 files, 200 tables and 20 GiB, and a table up to 2 GiB as stored, 2 GiB uncompressed and 2,000,000 rows.",
    );
    expect(out).toContain("Glacier");
    // An install reads more, as its settings have it.
    vi.stubEnv("NEXT_PUBLIC_FOUNDRY_MODE", "local");
    const local = await load();
    expect(text(local.guide(local.form("s3")))).toContain(
      "10,000 files, 200 tables and 100 GiB, and a table up to 4 GiB as stored, 4 GiB uncompressed and 100,000,000 rows, unless your install’s settings say otherwise. A table with a file in Glacier",
    );
  });

  it("S3 says where each other store makes its key and what its endpoint is", async () => {
    const t = await load();
    const markup = t.guide(t.form("s3"));
    expect(hrefs(markup)).toEqual(
      expect.arrayContaining([
        "https://dash.cloudflare.com/?to=/:account/r2/overview",
        "https://developers.cloudflare.com/r2/api/tokens/",
        "https://www.backblaze.com/docs/cloud-storage-create-and-manage-app-keys",
        "https://www.backblaze.com/docs/cloud-storage-call-the-s3-compatible-api",
        "https://docs.wasabi.com/docs/creating-a-new-access-key",
        "https://docs.wasabi.com/docs/what-are-the-service-urls-for-wasabi-s-different-storage-regions",
      ]),
    );
    const out = text(markup);
    expect(out).toContain("https://<ACCOUNT_ID>.r2.cloudflarestorage.com");
    expect(out).toContain("Object Read only");
    expect(out).toContain("https://s3.<region>.backblazeb2.com");
    expect(out).toContain("us-west-004, goes under Advanced › Region");
    expect(out).toContain("eu-central-1, goes under Advanced › Region");
    expect(out).toContain("S3 API address over HTTPS (not its console’s)");
    expect(out).toContain(
      "for a sub-user with a read-only policy, such as WasabiReadOnlyAccess, attached",
    );
  });
});

describe("IAM steps", () => {
  const setup = {
    principalArn: "arn:aws:iam::111122223333:role/foundry-connector",
    externalId: "ext-123",
  };
  // Where the inline policy goes: on the role's (or user's) Permissions tab
  // once it exists, not in Create role's Add permissions, which only attaches
  // managed policies.
  const inline = "Add permissions › Create inline policy › JSON";

  it("S3's role is created with the trust policy, then given its inline policy", async () => {
    const t = await load();
    const markup = t.html(
      t.createElement(t.S3Fields, {
        form: t.form("s3", { access: "role", bucket: "acme-data" }),
        setup,
        editing: false,
        storedKey: false,
        onChange: () => {},
      }),
    );
    const out = text(markup);
    expect(out).toContain("Roles › Create role");
    expect(out).toContain("create the role with no permissions");
    expect(out).toContain(`On the role’s Permissions tab, click ${inline}`);
    expect(hrefs(markup)).toContain("https://console.aws.amazon.com/iam/");
    for (const l of links(markup))
      expect(l).toMatchObject({ target: "_blank", rel: "noopener noreferrer" });
  });

  it("S3's IAM user gets its inline policy, then an access key, where IAM has them", async () => {
    const t = await load();
    const out = text(
      t.html(
        t.createElement(t.S3Fields, {
          form: t.form("s3", { access: "keys", bucket: "acme-data" }),
          setup,
          editing: false,
          storedKey: false,
          onChange: () => {},
        }),
      ),
    );
    expect(out).toContain("Users › Create user");
    expect(out).toContain(inline);
    expect(out).toContain("Security credentials tab, click Create access key");
    expect(out).toContain("Third-party service");
  });

  it("Redshift's role gets its inline policy once created", async () => {
    const t = await load();
    const markup = t.html(
      t.createElement(t.RedshiftFields, {
        form: t.form("redshift", {
          access: "role",
          host: "acme.c7tj4example.eu-west-2.redshift.amazonaws.com",
        }),
        setup,
        editing: false,
        storedPassword: false,
        keyFocus: {},
        onChange: () => {},
      }),
    );
    expect(text(markup)).toContain(
      `On the role’s Permissions tab, click ${inline}`,
    );
    expect(hrefs(markup)).toContain("https://console.aws.amazon.com/iam/");
  });

  it("Redshift's role grants quote the schema", async () => {
    const t = await load();
    const grants = (schema: string) =>
      text(
        t.html(
          t.createElement(t.RedshiftFields, {
            form: t.form("redshift", {
              access: "role",
              roleArn: "arn:aws:iam::111122223333:role/helix-foundry",
              schema,
            }),
            setup,
            editing: false,
            storedPassword: false,
            keyFocus: {},
            onChange: () => {},
          }),
        ),
      );
    const user = grants("user");
    expect(user).toContain(
      'GRANT USAGE ON SCHEMA "user" TO "IAMR:helix-foundry";',
    );
    expect(user).toContain(
      'GRANT SELECT ON ALL TABLES IN SCHEMA "user" TO "IAMR:helix-foundry";',
    );
    expect(user).toContain(
      'ALTER DEFAULT PRIVILEGES IN SCHEMA "user" GRANT SELECT ON TABLES TO "IAMR:helix-foundry";',
    );
    expect(grants('Sales "EU"')).toContain(
      'GRANT USAGE ON SCHEMA "Sales ""EU""" TO "IAMR:helix-foundry";',
    );
    expect(grants("")).toContain(
      'GRANT USAGE ON SCHEMA "public" TO "IAMR:helix-foundry";',
    );
  });
});
