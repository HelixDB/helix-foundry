import {
  expect,
  test as base,
  type Locator,
  type Page,
} from "@playwright/test";
import { e2eLocalPorts } from "../../../mock/env";
import type { PlanKnob } from "../../../mock/routes/billing";
import {
  choose,
  createdOntology,
  addData,
  explorer,
  pickKind,
  file,
  makeContractsCurrent,
  postToWfe,
  reviewOntology,
  uploadAndLoadContract,
  uploadCard,
} from "../support/mock";

// A local build (src/shared/deployment.ts) against its own mock, which plays a
// local API: one owner (Ada) and no sign-in, team or billing, and every
// connector open to every workspace.

const MOCK = `http://127.0.0.1:${e2eLocalPorts.mock}`;
// Whether the AI form holds `text`, in its words or a field's value (models
// a field names are typed in).
const holds = (form: Locator, text: string) =>
  expect
    .poll(async () => {
      const values = await form
        .locator("input")
        .evaluateAll((els) => els.map((e) => (e as HTMLInputElement).value));
      return [await form.innerText(), ...values].join("\n");
    })
    .toContain(text);
const configure = (config: {
  refuseLocalToken?: boolean;
  // The install's AI provider (mock/routes/ai.ts), found on its machine
  // unless its .env names it (aiDefaultNamed): false, none; "ollama",
  // Ollama's. aiDetect is what looking again finds ("both": an
  // ANTHROPIC_API_KEY and an OPENAI_API_KEY, OpenAI beside Claude for
  // Founder); aiDefaultExtra, OpenAI beside the default.
  aiDefault?: boolean;
  aiDefaultKind?: "ollama";
  aiDefaultNamed?: boolean;
  // Its .env names a default it can't use: none, and why.
  aiDefaultProblem?: string;
  // Its .env names an extra beside the default it can't use: the default
  // runs without it, and why.
  aiExtraProblem?: string;
  // Its .env's default failed its test as the install started.
  aiDefaultTestFailure?: {
    probeRole: string;
    probeFailure: string;
    probeDetail?: string;
    probeMessage?: string;
  };
  aiDetect?: "anthropic" | "both" | "ollama" | "none";
  aiDefaultExtra?: boolean;
  // false: the bundled Ollama isn't running.
  ollamaBundled?: boolean;
  // Ada's one workspace is a new install's, "My workspace", with nothing in
  // it (mock/state.ts).
  freshInstall?: boolean;
  aiProbeMs?: number;
  ontologyStepMs?: number;
  // A new draft stops early at its time cap, continuable.
  ontologyStopsEarly?: boolean;
  // A new generation's agent asks before it drafts.
  ontologyQuestions?: boolean;
  loadStepMs?: number;
  askStepMs?: number;
  askOutcome?: "budget_exhausted";
  askBudgetLimit?: null;
  // false: Founder is off (mock/routes/agent.ts whileOn).
  agentEnabled?: boolean;
  agentStepMs?: number;
  // Founder's helpers (mock/routes/agent-hosts.ts).
  agentHosts?: {
    name: string;
    runtimes: ("claude_code" | "codex")[];
    online?: boolean;
    account?: { state: string; subscription?: string } | null;
    // Its Codex's version: the oldest Foundry runs (0.169.0) by default.
    codexVersion?: string;
  }[];
  automationStepMs?: number;
  // Its owner set up SMTP (local.mail): it sends the emails people asked
  // for, as the backend's Host.SendsMail.
  localMail?: boolean;
  automationsDisabled?: boolean;
  // Seeds "Contracts by area", split into core and billing and loaded in
  // full (splitAndLoad); per subgraph, the tables synced since.
  reloadFixture?: boolean;
  tablesBehind?: Record<string, number>;
  // A plan that ended: an install holds none, so it changes nothing.
  foundryPlans?: Record<string, PlanKnob>;
}) =>
  fetch(`${MOCK}/__mock/config`, {
    method: "POST",
    body: JSON.stringify(config),
  });

const test = base.extend<{ fresh: void }>({
  fresh: [
    // Playwright fixtures must destructure their first argument.
    // eslint-disable-next-line no-empty-pattern
    async ({}, use) => {
      await fetch(`${MOCK}/__mock/reset`, { method: "POST" });
      await use();
    },
    { auto: true },
  ],
});

// Creates Globex from the account menu: a new workspace, which opens on its
// onboarding, the first ontology's wizard, until it has an ontology.
async function createGlobex(page: Page) {
  await page.goto("/");
  await page
    .getByRole("button", { name: "Account and workspace: Acme" })
    .click();
  await page.getByRole("menuitem", { name: "Create workspace" }).click();
  const create = page.getByRole("dialog", { name: "Create a workspace" });
  await expect(create).toContainText(
    "A new workspace starts with its own data and ontology.",
  );
  await create.getByLabel("Workspace name").fill("Globex");
  await create.getByRole("button", { name: "Create workspace" }).click();
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(
    page.getByRole("button", { name: "Account and workspace: Globex" }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { level: 1, name: "Get started" }),
  ).toBeVisible();
}

test("opens straight into the workspace's main page, Ask", async ({ page }) => {
  // No landing page: / is the app, keeping the link's query.
  const home = await page.request.get("/?a=1", { maxRedirects: 0 });
  expect(home.status()).toBe(307);
  expect(home.headers().location).toBe("/ask?a=1");
  await page.goto("/");
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts$/);
  // Founder's page: a new chat.
  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "What do you want to know about Customer contracts?",
    }),
  ).toBeVisible();

  // The hosted Getting started card is not offered locally.
  const production = page.getByRole("region", { name: "Getting started" });
  await expect(production).toHaveCount(0);

  // The picker names no dashboard and no team.
  await page.goto("/workspaces");
  await expect(
    page.getByText("Each workspace keeps its own data and ontologies."),
  ).toBeVisible();

  // No sign-in page: it opens the main page.
  await page.goto("/login?return_to=/data");
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts$/);
});

test("serves agents and crawlers nothing", async ({ page }) => {
  for (const path of [
    "/llms.txt",
    "/llms-full.txt",
    "/.well-known/mcp.json",
    "/.well-known/ai-catalog.json",
  ])
    expect((await page.request.get(path)).status(), path).toBe(404);
  const robots = await page.request.get("/robots.txt");
  expect((await robots.text()).trim()).toBe("User-Agent: *\nDisallow: /");
  // Markdown asked of / is still the app.
  const home = await page.request.get("/", {
    headers: { accept: "text/markdown" },
    maxRedirects: 0,
  });
  expect(home.status()).toBe(307);
  expect(home.headers().location).toBe("/ask");
});

test("opens a new install in its workspace's onboarding, never the workspace picker", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await configure({ freshInstall: true });
  await page.goto("/");
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Get started" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Account and workspace: My workspace" }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Create your first workspace" }),
  ).toHaveCount(0);
  // The same two cards as hosted: Set up here first, then its agent on the
  // local MCP.
  await expect(page.getByRole("button", { name: "Set up here" })).toBeVisible();
  await expect(page.locator(".on-start-card").first()).toContainText(
    "Set up here",
  );
  await page.getByRole("button", { name: "Copy prompt", exact: true }).click();
  const prompt = await page.evaluate(() => navigator.clipboard.readText());
  expect(prompt).toContain("http://localhost:8081/mcp");
  // The owner token goes into the client's MCP settings, read from the
  // secrets volume, never a shell variable.
  expect(prompt).toContain(
    "docker compose exec -T foundry cat /secrets/site-token",
  );
  expect(prompt).not.toContain("FOUNDRY_LOCAL_TOKEN");
  expect(prompt).toContain("My workspace");
  expect(prompt).not.toContain("mcp.helix-db.com");
  expect(prompt).not.toContain("helix_signup");

  // Another workspace is still made from the account menu, and opens on its own
  // onboarding.
  await page
    .getByRole("button", { name: "Account and workspace: My workspace" })
    .click();
  await page.getByRole("menuitem", { name: "Create workspace" }).click();
  const create = page.getByRole("dialog", { name: "Create a workspace" });
  await create.getByLabel("Workspace name").fill("Globex");
  await create.getByRole("button", { name: "Create workspace" }).click();
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(
    page.getByRole("button", { name: "Account and workspace: Globex" }),
  ).toBeVisible();
});

// The first run: a new install's onboarding opens the sample company's
// page, which connects Acme Corp's PostgreSQL database (the stack's
// acme-db), uploads its documents, shows the goal and the ontology made
// from its ready-made draft, loads it, and offers its questions. A reload
// carries on with what it made.
test("walks a new install through the sample company, from its database to Ask", async ({
  page,
}) => {
  // A local build against the mock has no client id: it loads no analytics
  // tracker, nor the SDK's loader, and sends nothing (src/web/telemetry.tsx).
  // An image's would ask /telemetry first, which says yes unless the owner
  // turned it off (src/server/telemetry.ts).
  expect(await (await page.request.get("/telemetry")).json()).toEqual({
    enabled: true,
  });
  const tracked: string[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).hostname.endsWith("databuddy.cc"))
      tracked.push(request.url());
  });
  page.on("response", async (response) => {
    if (response.request().resourceType() !== "script") return;
    const text = await response.text().catch(() => "");
    if (text.includes("Databuddy: No client ID found"))
      tracked.push(response.url());
  });
  await configure({ freshInstall: true, ontologyStepMs: 300, loadStepMs: 200 });
  await page.goto("/");
  await page
    .getByRole("link", { name: "Or look around a sample company first" })
    .click();
  await expect(page).toHaveURL(/\/ontology\/sample$/);
  await expect(
    page.getByRole("heading", {
      level: 1,
      name: "Acme Corp, a sample company",
    }),
  ).toBeVisible();
  const steps = page.getByRole("list", { name: "Steps" });
  await expect(steps).toContainText("6 tables, 1,121 rows", {
    timeout: 30_000,
  });
  await expect(steps).toContainText("which renewals are at risk", {
    timeout: 30_000,
  });
  await expect(steps).toContainText("9 types and 11 links", {
    timeout: 30_000,
  });
  await page.reload();
  // Once loaded, the tour asks the draft's first question itself.
  await expect(
    steps.getByRole("article", {
      name: "Question: Which roles do our contacts play, and how many hold each?",
    }),
  ).toBeVisible({ timeout: 60_000 });
  await page.getByRole("link", { name: "Ask your own question" }).click();
  // Founder's page offers the draft's questions as cards.
  await expect(
    page
      .getByRole("tabpanel", { name: "Questions" })
      .locator(".fd-card-prompt")
      .first(),
  ).toBeVisible();

  // Acme Corp's database is a connection in Data, like any other, and every
  // page says this is the sample, with the way on to its last step once the
  // question this test left behind has ended.
  await page.goto("/data");
  await expect(
    page.getByText("Acme Corp", { exact: true }).first(),
  ).toBeVisible();
  await expect(
    page
      .getByRole("region", { name: "Sample data" })
      .getByRole("link", { name: "Get started with your own data" }),
  ).toHaveAttribute("href", "/ontology/sample#own-data", { timeout: 60_000 });
  expect(await page.locator("script[data-databuddy-injected]").count()).toBe(0);
  expect(tracked).toEqual([]);
});

// With no provider, the sample asks for one; Settings has the way back to
// the onboarding in its sidebar, and a provider whose test passes goes
// back by itself, where the sample adds.
test("asks for an AI provider before adding the sample company, then goes back to it", async ({
  page,
}) => {
  await configure({
    freshInstall: true,
    aiDefault: false,
    aiProbeMs: 600,
    ontologyStepMs: 300,
    loadStepMs: 200,
  });
  await page.goto("/");
  const sample = page.getByRole("link", {
      name: "Or look around a sample company first",
    }),
    gate = page.getByRole("note").filter({
      hasText: "Adding the sample needs an AI provider",
    }),
    first = page.getByRole("heading", {
      level: 1,
      name: "Get started",
    });
  await sample.click();
  await expect(page).toHaveURL(/\/ontology\/sample$/);
  await expect(gate).toBeVisible();

  await gate.getByRole("link", { name: "Choose a provider" }).click();
  await expect(page).toHaveURL(/\/settings\/ai$/);
  const nav = page.getByRole("navigation", { name: "Main navigation" });
  await expect(nav.getByRole("link")).toHaveCount(1);
  await nav.getByRole("link", { name: "Get started" }).click();
  await expect(first).toBeVisible();

  await sample.click();
  await expect(page).toHaveURL(/\/ontology\/sample$/);
  await gate.getByRole("link", { name: "Choose a provider" }).click();
  await page.getByRole("radio", { name: "Claude", exact: true }).check();
  await page.getByLabel("API key").fill("sk-ant-api03-local-0123456789abcd");
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(page.getByText("AI models now run on Claude.")).toBeVisible();
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(first).toBeVisible();
  await sample.click();
  await expect(page).toHaveURL(/\/ontology\/sample$/);
  await expect(
    page.getByRole("link", { name: "Ask your own question" }),
  ).toBeVisible({
    timeout: 60_000,
  });
});

test("keeps the workspaces and settings in the account menu", async ({
  page,
}) => {
  await page.goto("/");
  await page.getByRole("button", { name: "Account" }).click();
  const menu = page.getByRole("menu");
  await expect(menu.getByRole("menuitem", { name: "Settings" })).toBeVisible();
  // No sign-out: a local build has no sign-in.
  await expect(menu.getByRole("menuitem")).toHaveText([
    "All workspaces",
    "Create workspace",
    "Settings",
  ]);
  // No usage: a local install bills nothing, and its API serves none.
  await expect(menu).not.toContainText("Usage");

  await menu.getByRole("menuitem", { name: "Settings" }).click();
  // Slack is Connectors' (tests/e2e/local/slack.spec.ts), and a local
  // install has no members, access, plan, usage or connected apps (no Helix
  // to register them with).
  const panel = page.getByRole("navigation", { name: "Settings pages" });
  await expect(panel.getByRole("link")).toHaveText([
    "Appearance",
    "Threads",
    "General",
    "Security",
    "AI models",
    "Observability",
  ]);
  // A local build's agents connect through its own MCP, not Helix's: Threads
  // holds the workspace's Answers.
  await panel.getByRole("link", { name: "Threads" }).click();
  await expect(page.getByText(/agents’ through the MCP\./)).toBeVisible();
  await expect(page.getByText(/Helix MCP/)).toHaveCount(0);
  await expect(page.getByText("Helix dashboard")).toHaveCount(0);
  for (const path of [
    "/settings/members",
    "/settings/billing",
    "/settings/usage",
    "/settings/limits",
    "/settings/apps",
    "/oauth/authorize",
  ]) {
    await page.goto(path);
    await expect(
      page.getByRole("heading", { name: "Page not found" }),
    ).toBeVisible();
  }
});

test("has no plan to try or to end", async ({ page }) => {
  await configure({ foundryPlans: { ws_acme: { ended: "trial" } } });
  await page.goto("/data/connections/conn_acme_stripe");
  await page.getByRole("button", { name: "Sync now" }).click();
  await expect(page.getByRole("button", { name: "Syncing…" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Sync now" })).toBeEnabled({
    timeout: 15_000,
  });
  await expect(page.locator(".wk-plan-line")).toHaveCount(0);
  await page.goto("/ontology/new");
  await expect(
    page.getByRole("heading", { name: "Foundry has stopped" }),
  ).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Skip" })).toBeVisible();
});

test("offers every connector to a new workspace", async ({ page }) => {
  // Its onboarding's sources step adds data through the Data area's picker.
  await createGlobex(page);
  await page.getByRole("button", { name: "Set up here" }).click();
  // No company domain: the owner is owner@localhost.
  await expect(page.getByLabel("Company website")).toHaveValue("");
  await page.getByRole("button", { name: "Skip" }).click();
  await page.getByRole("button", { name: "Add data" }).first().click();
  const picker = page.locator("dialog[open]");
  await expect(picker).toHaveAccessibleName("Add data");
  for (const name of ["PostgreSQL", "MySQL", "Amazon S3"])
    await expect(
      picker.getByRole("button", { name, exact: true }),
    ).toBeVisible();
  // Local MCP supports connectors and documents; API sources remain hosted-only.
  await expect(picker.getByText(/From your/)).toHaveCount(0);
  await expect(
    picker.getByRole("button", { name: "API source", exact: true }),
  ).toHaveCount(0);
  await picker.getByRole("button", { name: "PostgreSQL", exact: true }).click();
  await expect(picker.getByRole("note")).toHaveCount(0);
  // A database on this computer is the Docker host, not the pod's loopback.
  await expect(picker).toContainText(
    "Foundry connects from inside Docker, so a database on this computer is host.docker.internal, not localhost, and must accept connections from Docker’s network. If it has no TLS, choose No TLS under Connection options.",
  );
  await expect(picker.getByLabel("Host")).toBeVisible();
});

test("connects GitHub and Linear with a key, never by signing in", async ({
  page,
}) => {
  // No accounts to sign in with: a local install has no WorkOS.
  await page.goto("/data?add=github");
  const form = addData(page);
  await expect(
    page.getByRole("heading", { level: 1, name: "GitHub" }),
  ).toBeVisible();
  await expect(form.getByLabel("Personal access token")).toBeVisible();
  await expect(
    form.getByRole("button", { name: /Connect with GitHub/ }),
  ).toHaveCount(0);
  await page.getByRole("link", { name: "New connector" }).click();
  await pickKind(page, "Linear");
  await expect(form.getByLabel("Personal API key")).toBeVisible();
  await expect(form.getByText(/Connect with Linear/)).toHaveCount(0);
  // The local API offers neither kind by signing in.
  const kinds = (
    await page.request
      .get("/papi/v1/workspaces/ws_acme/foundry/connector-kinds")
      .then((r) => r.json())
  ).kinds as { kind: string; signIn?: boolean }[];
  expect(kinds.filter((k) => k.signIn)).toEqual([]);
});

test("offers no Clay: no tile, ?add=clay opens the kinds, and its page is no connector", async ({
  page,
}) => {
  // Clay's HTTP API column posts to the HTTP door, which a local build has none of.
  await page.goto("/data/new");
  const picker = page.locator(".dc-picker");
  await expect(
    picker.getByRole("link", { name: "PostgreSQL", exact: true }),
  ).toBeVisible();
  await expect(
    picker.getByRole("link", { name: "Clay", exact: true }),
  ).toHaveCount(0);
  await page.getByRole("searchbox", { name: "Search connectors" }).fill("clay");
  await expect(picker.getByText("No connector matches “clay”")).toBeVisible();
  await expect(picker.getByRole("link")).toHaveCount(0);

  await page.goto("/data?add=clay");
  await expect(page).toHaveURL(/\/data\/new$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "New connector" }),
  ).toBeVisible();

  await page.goto("/data/new/clay");
  await expect(
    page.getByRole("heading", { level: 1, name: "Unknown connector" }),
  ).toBeVisible();
  await expect(
    page.getByText("Foundry has no connector of that name"),
  ).toBeVisible();
  await expect(page.getByLabel("Name")).toHaveCount(0);
  await page.getByRole("link", { name: "All connectors", exact: true }).click();
  await expect(page).toHaveURL(/\/data\/new$/);
});

test("has no New API source in the palette", async ({ page }) => {
  await page.goto("/data");
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("new");
  await expect(
    palette.getByRole("option", { name: /Create an ontology/ }),
  ).toBeVisible();
  await expect(
    palette.getByRole("option", { name: /New API source/ }),
  ).toHaveCount(0);
});

test("sends feedback and connector requests as GitHub issues it fills in", async ({
  page,
  context,
}) => {
  // An install has no Helix to tell: it opens GitHub's new-issue page, which
  // the person reads and sends there.
  await context.route("https://github.com/**", (route) =>
    route.fulfill({ status: 200, contentType: "text/html", body: "issue" }),
  );
  await page.goto("/data");
  await page.getByRole("button", { name: "Feedback" }).click();
  const dialog = page.getByRole("dialog", { name: "Send feedback" });
  await expect(dialog).toContainText("opens an issue on GitHub");
  await dialog
    .getByLabel("What happened, and what did you expect?")
    .fill("The sync stalled\nafter an hour");
  let opened = context.waitForEvent("page");
  await dialog.getByRole("button", { name: "Open a GitHub issue" }).click();
  let issue = await opened;
  await issue.waitForURL(/github\.com/);
  let url = new URL(issue.url());
  expect(url.pathname).toBe("/helixdb/helix-foundry/issues/new");
  expect(url.searchParams.get("title")).toBe("Bug: The sync stalled");
  expect(url.searchParams.get("body")).toBe(
    "The sync stalled\nafter an hour\n\n---\nPage: /data\nFoundry, local build",
  );
  await expect(dialog).toHaveCount(0);
  await issue.close();

  await page.getByRole("button", { name: "Request a connector" }).click();
  const request = page.getByRole("dialog", { name: "Request a connector" });
  await request.getByLabel("Tool or database").fill("DuckDB");
  opened = context.waitForEvent("page");
  await request.getByRole("button", { name: "Open a GitHub issue" }).click();
  issue = await opened;
  await issue.waitForURL(/github\.com/);
  url = new URL(issue.url());
  expect(url.searchParams.get("title")).toBe("Connector request: DuckDB");
  expect(url.searchParams.get("body")).toContain("Connector: DuckDB");
});

test("creates a database in this computer's Helix, without a plan or keys to revoke", async ({
  page,
}) => {
  // Globex is new: in the hosted site it has no Helix plan for a database.
  // Its first ontology goes on a new database, named as it, in a new
  // project named as the workspace. A document uploaded in its onboarding
  // gives the first draft something to read.
  await createGlobex(page);
  await page.getByRole("button", { name: "Set up here" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  // The sources step offers no API source, and says nothing of the
  // records an app sends one.
  await expect(
    page.getByRole("button", { name: "New API source" }),
  ).toHaveCount(0);
  await expect(page.getByText(/records your own app sends/)).toHaveCount(0);
  const chooser = page.waitForEvent("filechooser");
  await page.getByRole("button", { name: "Upload documents" }).click();
  await (
    await chooser
  ).setFiles([file("renewals.md", "# Renewals\n\nGlobex renews every March.")]);
  await expect(uploadCard(page, "renewals.md")).toContainText("Uploaded");
  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  // This install has no SMTP, so nothing promises an email.
  await expect(
    page.getByText(
      "Foundry creates it, its agent drafts it, then Foundry loads it.",
      {
        exact: true,
      },
    ),
  ).toBeVisible();
  await expect(page.getByText(/emails you/)).toHaveCount(0);
  await page.getByRole("button", { name: "Create and generate" }).click();
  await createdOntology(page);
  await expect(page.getByText(/emails you/)).toHaveCount(0);
  // The page the wizard lands on, where the hosted site notes the key.
  await expect(page.getByText("Ontology generation")).toBeVisible();
  await expect(page.getByText(/first API key/)).toHaveCount(0);
  await expect(page.getByText("Helix dashboard")).toHaveCount(0);
});

test("runs AI on the install's default, or the owner's Claude key without a plan", async ({
  page,
}) => {
  await configure({ aiProbeMs: 600 });
  await page.goto("/settings/ai");
  const setting = page.locator(".hf-panel").filter({
    has: page.getByRole("heading", { name: "Choose where AI runs" }),
  });
  await expect(
    setting.getByRole("radio", { name: "Install default", exact: true }),
  ).toBeChecked();
  // How the install found it.
  await holds(
    setting,
    "Using Claude: Foundry was started with an ANTHROPIC_API_KEY. Sent to Anthropic under your API key.",
  );
  await expect(
    page.getByRole("radio", { name: "Install default", exact: true }),
  ).toBeChecked();
  // No People enrichment here: what is sent says nothing of it.
  await expect(page.getByText(/context\.dev/)).toHaveCount(0);

  await page.getByRole("radio", { name: "Claude", exact: true }).check();
  // No plan is sold: no Pro gate.
  await expect(page.getByText(/needs Foundry Pro/)).toHaveCount(0);
  await page.getByLabel("API key").fill("sk-ant-api03-local-0123456789wxyz");
  await page.getByRole("button", { name: "Test and save" }).click();
  await page
    .getByRole("dialog", { name: "Change where AI runs?" })
    .getByRole("button", { name: "Test and save" })
    .click();
  await expect(page.getByText("AI models now run on Claude.")).toBeVisible();
  await expect(
    setting.getByRole("radio", { name: "Claude", exact: true }),
  ).toBeChecked();

  await page
    .getByRole("radio", { name: "Install default", exact: true })
    .check();
  await page.getByRole("button", { name: "Use the install default" }).click();
  await page
    .getByRole("dialog", { name: "Change where AI runs?" })
    .getByRole("button", { name: "Switch" })
    .click();
  await expect(
    page.getByText("AI models now run on the install default."),
  ).toBeVisible();
});

test("runs AI on OpenAI or an Azure OpenAI resource without a plan, from no provider", async ({
  page,
}) => {
  await configure({ aiDefault: false, aiProbeMs: 600 });
  await page.goto("/settings/ai");
  const setting = page.locator(".hf-panel").filter({
    has: page.getByRole("heading", { name: "Choose where AI runs" }),
  });
  await expect(setting).toContainText("No AI provider was found.");

  // Nothing runs yet, so nothing to confirm.
  await page.getByRole("radio", { name: "OpenAI", exact: true }).check();
  await expect(page.getByText(/needs Foundry Pro/)).toHaveCount(0);
  await page.getByLabel("API key").fill("sk-proj-local-0123456789abcdefwxyz");
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(page.getByText("AI models now run on OpenAI.")).toBeVisible();
  await expect(
    setting.getByRole("radio", { name: "OpenAI", exact: true }),
  ).toBeChecked();
  await holds(setting, "gpt-6.1-sol");

  // An Azure deployment Helix has no price for, at the owner's rates.
  await page.getByRole("radio", { name: "Azure OpenAI", exact: true }).check();
  await page.getByLabel("Endpoint").fill("https://acme.services.ai.azure.com");
  await page.getByLabel("Deployment", { exact: true }).fill("local-gpt");
  await choose(
    page.getByRole("combobox", { name: "Priced as" }),
    /^Enter prices/,
  );
  await page.getByLabel("Input", { exact: true }).fill("0.4");
  await page.getByLabel("Output", { exact: true }).fill("1.6");
  await page.getByLabel("Cached input").fill("0.1");
  await page.getByLabel("API key").fill("0123456789abcdef0123456789abcdef");
  await page.getByRole("button", { name: "Test and save" }).click();
  await page
    .getByRole("dialog", { name: "Change where AI runs?" })
    .getByRole("button", { name: "Test and save" })
    .click();
  await expect(
    page.getByText("AI models now run on Azure OpenAI."),
  ).toBeVisible();
  await holds(
    setting,
    "Sent to your Azure OpenAI resource at acme.services.ai.azure.com.",
  );
  await holds(setting, "local-gpt");
  await expect(page.getByLabel("Cached input")).toHaveValue("0.1");
});

test("runs AI on an OpenAI-compatible server on this computer, over http", async ({
  page,
}) => {
  await configure({ aiDefault: false, aiProbeMs: 600 });
  await page.goto("/settings/ai");
  const setting = page.locator(".hf-panel").filter({
    has: page.getByRole("heading", { name: "Choose where AI runs" }),
  });
  await page
    .getByRole("radio", { name: "Custom (OpenAI-compatible)", exact: true })
    .check();
  // No plan is sold: no Pro gate.
  await expect(page.getByText(/needs Foundry Pro/)).toHaveCount(0);
  const url = page.getByLabel("Base URL");
  await expect(url).toHaveAttribute(
    "placeholder",
    "http://host.docker.internal:1234/v1",
  );
  await expect(
    page.getByText(
      /A server on this computer is host\.docker\.internal, not localhost/,
    ),
  ).toBeVisible();
  await url.fill("http://host.docker.internal:1234");
  await expect(
    page.getByText(
      "Most servers answer under /v1: add it unless yours says otherwise.",
    ),
  ).toBeVisible();
  await url.fill("http://host.docker.internal:1234/v1");
  await page.getByLabel("Model name").fill("qwen/qwen3-8b");
  await expect(page.getByRole("combobox", { name: "Cost" })).toHaveText(
    /^Don’t track cost/,
  );
  // LM Studio takes no key; nothing runs yet, so nothing to confirm.
  const put = page.waitForRequest(
    (r) => r.method() === "PUT" && r.url().endsWith("/foundry/ai"),
  );
  await page.getByRole("button", { name: "Test and save" }).click();
  const model = { name: "qwen/qwen3-8b", free: {} };
  expect((await put).postDataJSON()).toEqual({
    provider: {
      openaiCompatible: {
        baseUrl: "http://host.docker.internal:1234/v1",
        api: "FOUNDRY_AI_COMPAT_API_CHAT_COMPLETIONS",
        maxCallsInFlight: 4,
      },
    },
    models: { draft: model, ask: model, extract: model, verify: model },
  });
  await expect(
    page.getByText("AI models now run on host.docker.internal."),
  ).toBeVisible();
  await expect(
    setting.getByRole("radio", {
      name: "Custom (OpenAI-compatible)",
      exact: true,
    }),
  ).toBeChecked();
  await holds(
    setting,
    "Sent to host.docker.internal. Helix can’t see where that endpoint sends it.",
  );
  await holds(setting, "qwen/qwen3-8b");

  // Another server is a switch: its ids name its base URL, so documents are
  // read again. One that isn't running fails its test; the setting stays.
  await url.fill("http://lmstudio.invalid:1234/v1");
  await page.getByRole("button", { name: "Test and save" }).click();
  const confirm = page.getByRole("dialog", { name: "Change where AI runs?" });
  await expect(confirm).toContainText(
    "New drafts, document reads and questions run on lmstudio.invalid. Documents are read again at your cost on their next load.",
  );
  await confirm.getByRole("button", { name: "Test and save" }).click();
  await expect(
    page.getByRole("alert").filter({ hasText: "stay active" }),
  ).toHaveText(
    "lmstudio.invalid didn’t answer the test, after retries. Try again in a while. Your current settings stay active.",
  );
  // The form keeps the attempt to fix; reloaded, it starts from the setting.
  await page.reload();
  await holds(setting, "Sent to host.docker.internal.");
});

test("runs AI on Ollama with no key, once a test on a window and model it can run passes", async ({
  page,
}) => {
  await configure({ aiDefault: false, aiProbeMs: 600 });
  await page.goto("/settings/ai");
  const setting = page.locator(".hf-panel").filter({
    has: page.getByRole("heading", { name: "Choose where AI runs" }),
  });
  const failure = page
    .getByRole("alert")
    .filter({ hasText: "Your current settings stay active." });
  // First of the providers, on the bundled server, with no key to enter.
  const ollama = page.getByRole("radio", { name: "Ollama", exact: true });
  const field = page.getByRole("group", { name: "Model", exact: true });
  const model = field.getByRole("combobox", { name: "Model" }),
    named = field.getByLabel("Model name");
  await expect(ollama).toBeChecked();
  await expect(
    page.getByRole("group", { name: "Where AI runs" }).getByRole("radio"),
  ).toHaveCount(7);
  await expect(page.getByRole("combobox", { name: "Server" })).toContainText(
    "Bundled",
  );
  await expect(
    page.getByText(
      "The Ollama that runs with Foundry, from the compose file’s ollama profile: docker compose --profile ollama up -d.",
    ),
  ).toBeVisible();
  // The server's models, with their sizes: the one Foundry runs is chosen.
  await expect(model).toHaveText("qwen3.5:4b · 3.4 GB");
  await expect(field).toContainText("No cost is counted.");
  await expect(page.getByLabel("API key")).toHaveCount(0);
  await expect(
    page.getByText("a small local model may stop a draft early"),
  ).toBeVisible();
  await expect(
    page.getByText("Runs on this machine; nothing leaves it."),
  ).toBeVisible();
  // One it can't run is listed with why, and can't be chosen.
  await model.click();
  const unusable = page
    .getByRole("listbox")
    .getByRole("option", { name: /^embeddinggemma · 621 MB/ });
  await expect(unusable).toContainText("Not a chat model.");
  await expect(unusable).toBeDisabled();
  await expect(
    page.getByRole("listbox").getByRole("option", { name: /^qwen2\.5:0\.5b/ }),
  ).toContainText(
    "Its context window, 32,768 tokens, is under the 65,536 drafting needs.",
  );
  await unusable.click({ force: true });
  await page.keyboard.press("Escape");
  await expect(model).toHaveText("qwen3.5:4b · 3.4 GB");

  // A window drafting can't run in can't be saved, as the WFE refuses it.
  const window = page.getByLabel("Context window");
  await expect(window).toHaveValue("65536");
  await expect(
    page.getByText(
      "The tokens every task’s model loads with: drafting needs 65,536, questions 32,768 and the others 16,384.",
    ),
  ).toBeVisible();
  await window.fill("32768");
  await expect(
    page.getByText(
      "Enter a whole number of tokens, 65,536 to 1,048,576: drafting needs 65,536.",
    ),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Test and save" }),
  ).toBeDisabled();
  await window.fill("65536");

  // Another model by name, which the server hasn't pulled: one whose own
  // window is smaller fails its test.
  await choose(model, /^Another model/);
  await expect(named).toHaveValue("");
  await named.fill("qwen3.5-short");
  await expect(field).toContainText(
    "The server hasn’t pulled qwen3.5-short. Pull it there with ollama pull qwen3.5-short before testing it.",
  );
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(failure).toContainText(
    "The context window is too small for Foundry’s tasks: drafting needs 65,536 tokens, questions 32,768 and the others 16,384.",
  );
  await expect(setting).toContainText("No AI provider was found.");

  // So does a model the server hasn't pulled.
  await named.fill("qwen3.5-missing");
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(failure).toContainText(
    "Ollama has no model qwen3.5-missing. Pull it on the server with ollama pull qwen3.5-missing, or choose one it has.",
  );

  await choose(model, /^qwen3\.5:4b/);
  await expect(named).toHaveCount(0);
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(page.getByText("AI models now run on Ollama.")).toBeVisible();
  await expect(
    setting.getByRole("radio", { name: "Ollama", exact: true }),
  ).toBeChecked();
  await holds(setting, "Runs on this machine; nothing leaves it.");
  await expect(model).toHaveText("qwen3.5:4b · 3.4 GB");
  await expect(failure).toHaveCount(0);

  // On this computer, on Linux, needs Ollama listening for Docker, and
  // only for Docker: its API takes no key. Its most capable model is
  // chosen; its cloud model isn't one Foundry runs here.
  await choose(
    page.getByRole("combobox", { name: "Server" }),
    /^On this computer/,
  );
  await expect(
    page.getByText(
      "Ollama installed on this computer; on Linux, start it with OLLAMA_HOST=172.17.0.1, Docker’s bridge address, so Docker can reach it and your network can’t.",
    ),
  ).toBeVisible();
  await expect(model).toHaveText("qwen3.5:9b · 6.6 GB");
  await model.click();
  await expect(
    page
      .getByRole("listbox")
      .getByRole("option", { name: /^gpt-oss:120b-cloud/ }),
  ).toContainText(
    "Runs on ollama.com, so what it is sent would leave this computer.",
  );
  await page.keyboard.press("Escape");

  // Another server, which the work is sent to.
  await choose(page.getByRole("combobox", { name: "Server" }), /^Other/);
  const address = page.getByLabel("Server address");
  await address.fill("http://gpu.lan:11434?x=1");
  await expect(
    page.getByText(
      "Use an http:// or https:// address with no user, query or fragment.",
    ),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Test and save" }),
  ).toBeDisabled();
  // Its own address, not its OpenAI-compatible API's.
  await address.fill("http://gpu.lan:11434/v1");
  await expect(
    page.getByText(
      "Use the Ollama server’s address, like http://127.0.0.1:11434, without /api or /v1.",
    ),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Test and save" }),
  ).toBeDisabled();
  // One that doesn't answer, or is too old to say which models call
  // tools, says so; a model is still named by hand.
  await address.fill("http://gpu.invalid:11434");
  await expect(field).toContainText(
    "Nothing answered at http://gpu.invalid:11434. Check the address and that Ollama runs there.",
  );
  await expect(named).toHaveValue("qwen3.5:9b");
  await address.fill("http://old-gpu.lan:11434");
  await expect(field).toContainText(
    "This Ollama (0.5.7) is too old to say which models call tools. Update it from ollama.com.",
  );
  await choose(model, /^qwen3\.5:4b · 3\.4 GB/);
  await expect(field).toContainText(
    "This Ollama (0.5.7) is too old to say which models call tools.",
  );
  await address.fill("http://gpu.lan:11434");
  await expect(
    page.getByText("Sent to the Ollama server at gpu.lan."),
  ).toBeVisible();
  await expect(model).toHaveText("qwen3.5:4b · 3.4 GB");
  // The same kind and models: nothing to confirm.
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(setting).toContainText("Sent to the Ollama server at gpu.lan.", {
    timeout: 10_000,
  });
  // In force once its test passes, for the reload to read.
  await expect
    .poll(async () => {
      const res = await page.request.get(
        "/papi/v1/workspaces/ws_acme/foundry/ai",
      );
      return JSON.stringify((await res.json()).ai.active);
    })
    .toContain("gpu.lan");
  await page.reload();
  await expect(page.getByLabel("Server address")).toHaveValue(
    "http://gpu.lan:11434",
  );
  await expect(model).toHaveText("qwen3.5:4b · 3.4 GB");

  // The bundled server, once it stops, says how to start it.
  await configure({ ollamaBundled: false });
  await choose(page.getByRole("combobox", { name: "Server" }), /^Bundled/);
  await expect(field).toContainText(
    "The bundled Ollama isn't running. Start it with docker compose --profile ollama up -d.",
  );
  await expect(named).toBeVisible();
});

test("names an install default of Ollama its .env names", async ({ page }) => {
  await configure({ aiDefaultKind: "ollama", aiDefaultNamed: true });
  await page.goto("/settings/ai");
  const setting = page.locator(".hf-panel").filter({
    has: page.getByRole("heading", { name: "Choose where AI runs" }),
  });
  await expect(
    setting.getByRole("radio", { name: "Install default", exact: true }),
  ).toBeChecked();
  // The default's own models aren't listed: only where its work goes.
  await holds(setting, "Ollama, from .env. Sent to your Ollama server.");
  await expect(setting).not.toContainText("Using ");
});

test("says why the default its .env names can't be used, and runs on a card", async ({
  page,
}) => {
  await configure({
    aiDefaultProblem:
      "FOUNDRY_AI_ENDPOINT must be an Azure OpenAI endpoint, like https://<resource>.openai.azure.com",
    aiProbeMs: 600,
  });
  await page.goto("/settings/ai");
  await expect(page.getByRole("alert").first()).toHaveText(
    "The AI provider .env names (FOUNDRY_AI_PROVIDER) can’t be used: FOUNDRY_AI_ENDPOINT must be an Azure OpenAI endpoint, like https://<resource>.openai.azure.com. Choose one below, or fix .env and restart Foundry.",
  );
  await expect(
    page.getByRole("radio", { name: "Install default", exact: true }),
  ).toHaveCount(0);
  // The card is the way: an Azure resource's Target URI, its key typed.
  await page.getByRole("radio", { name: "Azure OpenAI", exact: true }).check();
  await page
    .getByLabel("Endpoint")
    .fill(
      "https://acme.openai.azure.com/openai/deployments/local-gpt/chat/completions?api-version=2025-01-01-preview",
    );
  await expect(page.getByLabel("Deployment", { exact: true })).toHaveValue(
    "local-gpt",
  );
  await choose(
    page.getByRole("combobox", { name: "Priced as" }),
    /^gpt-6\.1-sol/,
  );
  await page.getByLabel("API key").fill("0123456789abcdef0123456789abcdef");
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(
    page.getByText("AI models now run on Azure OpenAI."),
  ).toBeVisible();
  await expect(page.getByText(/can’t be used/)).toHaveCount(0);
});

test("says why an extra its .env names beside the default is left out, and the default still runs", async ({
  page,
}) => {
  await configure({
    aiDefaultNamed: true,
    aiExtraProblem: "FOUNDRY_AI_EXTRA_OPENAI_API_KEY is required",
  });
  await page.goto("/settings/ai");
  await expect(
    page.getByText(
      "The AI provider .env names runs, but Founder doesn’t offer the models beside it: FOUNDRY_AI_EXTRA_OPENAI_API_KEY is required. To offer them, fix .env and restart Foundry.",
    ),
  ).toBeVisible();
  await expect(
    page.getByRole("radio", { name: "Install default", exact: true }),
  ).toBeChecked();
});

test("says why the default its .env names failed its test at start, which still runs", async ({
  page,
}) => {
  await configure({
    aiDefaultNamed: true,
    aiDefaultTestFailure: {
      probeRole: "draft",
      probeFailure: "auth",
      probeMessage: "invalid x-api-key",
    },
  });
  await page.goto("/settings/ai");
  const failed = page
    .getByRole("alert")
    .filter({ hasText: "failed its test as Foundry started" });
  await expect(failed).toContainText(
    "It still runs, so its tasks may fail as the test did: fix .env and restart Foundry, or choose one below.",
  );
  await expect(failed).toContainText("Claude said: “invalid x-api-key”");
  await expect(
    page.getByRole("radio", { name: "Install default", exact: true }),
  ).toBeChecked();
});

test("finds a model pulled since the install started once Settings › AI models opens", async ({
  page,
}) => {
  // Nothing was found as the install started; a model has been pulled
  // since.
  await configure({ aiDefault: false, aiDetect: "ollama" });
  await page.goto("/ontology/ont_acme_contracts/generate");
  const gate = page.getByRole("note").filter({
    hasText: "Generating an ontology needs an AI provider",
  });
  await expect(gate).toBeVisible();
  await gate.getByRole("link", { name: "Choose a provider" }).click();
  await expect(page).toHaveURL(/\/settings\/ai$/);
  // Opening the page looks again, and the form starts from what it found.
  const setting = page.locator(".hf-panel").filter({
    has: page.getByRole("heading", { name: "Choose where AI runs" }),
  });
  await expect(
    setting.getByRole("radio", { name: "Install default", exact: true }),
  ).toBeChecked();
  await holds(
    setting,
    "Using qwen3.5:4b from the bundled Ollama: the most capable model it has that calls tools. Sent to your Ollama server.",
  );
  await expect(setting).not.toContainText("No AI provider was found.");
  // Drafts run on it, without a restart.
  await page.goto("/ontology/ont_acme_contracts/generate");
  await expect(
    page.getByRole("button", { name: "Generate", exact: true }),
  ).toBeEnabled();
  await expect(gate).toHaveCount(0);
});

test("finds both keys: Claude is the default, and Founder offers OpenAI's models beside it", async ({
  page,
}) => {
  await configure({ aiDetect: "both", agentStepMs: 100 });
  await page.goto("/settings/ai");
  const setting = page.locator(".hf-panel").filter({
    has: page.getByRole("heading", { name: "Choose where AI runs" }),
  });
  // Opening the page looks again, and says what it found.
  await holds(
    setting,
    "Using Claude: Foundry was started with an ANTHROPIC_API_KEY. Founder also offers OpenAI's models: Foundry was started with an OPENAI_API_KEY. Sent to Anthropic under your API key. Founder’s turns on OpenAI’s models: Sent to OpenAI under your API key, with response storage off.",
  );
  await openDock(page);
  const dock = dockOf(page);
  await dock.getByRole("button", { name: /^Model: / }).click();
  const menu = page.getByRole("menu", { name: /^Model: / });
  await expect(menu.getByText("Claude", { exact: true })).toBeVisible();
  await expect(menu.getByText("OpenAI", { exact: true })).toBeVisible();
  await menu.getByRole("menuitemradio", { name: /gpt-6\.1-sol/ }).click();
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByText("On gpt-6.1-sol", { exact: true })).toBeVisible();
});

test("runs AI on Amazon Bedrock without a plan, from no provider", async ({
  page,
}) => {
  await configure({ aiDefault: false, aiProbeMs: 600 });
  await page.goto("/settings/ai");
  const setting = page.locator(".hf-panel").filter({
    has: page.getByRole("heading", { name: "Choose where AI runs" }),
  });
  await expect(setting).toContainText("No AI provider was found.");
  await page
    .getByRole("radio", { name: "Amazon Bedrock", exact: true })
    .check();
  await expect(page.getByText(/needs Foundry Pro/)).toHaveCount(0);
  await choose(
    page.getByRole("combobox", { name: "Region" }),
    /^ap-southeast-2/,
  );
  await expect(page.getByLabel("Use the region’s FIPS endpoint")).toHaveCount(
    0,
  );
  // A model from Helix's table, for every task.
  await choose(
    page.getByRole("combobox", { name: "Model" }),
    /^amazon\.nova-pro-v1:0/,
  );
  await expect(
    page.getByText(
      "Every task runs on it: $0.8 in, $3.2 out per million tokens.",
    ),
  ).toBeVisible();
  await page.getByLabel("API key").fill("ABSKbG9jYWwtYmVkcm9jay0wMTIzNDU2wxyz");
  // Nothing runs yet, so nothing to confirm.
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(
    page.getByText("AI models now run on Amazon Bedrock."),
  ).toBeVisible();
  await expect(
    setting.getByRole("radio", { name: "Amazon Bedrock", exact: true }),
  ).toBeChecked();
  // A model in the region, so no inference profile runs it elsewhere.
  await holds(
    setting,
    "Sent to Amazon Bedrock in ap-southeast-2, under your AWS account.",
  );
  await expect(
    setting.locator(".choice-card").filter({ hasText: "Amazon Bedrock" }),
  ).not.toContainText("inference profile");
  await holds(setting, "amazon.nova-pro-v1:0");
  await expect(page.getByLabel("API key")).toHaveAttribute(
    "placeholder",
    "Leave blank to keep …wxyz",
  );
});

test("gates drafts and uploads until an AI provider is chosen", async ({
  page,
}) => {
  await configure({ aiDefault: false, aiProbeMs: 600 });
  // Generate says why it can't, and where to choose one.
  await page.goto("/ontology/ont_acme_contracts/generate");
  const gate = page.getByRole("note").filter({
    hasText: "Generating an ontology needs an AI provider",
  });
  await expect(gate).toContainText(
    "Choose where Foundry’s AI runs in Settings › AI models.",
  );
  await expect(
    page.getByRole("button", { name: "Generate", exact: true }),
  ).toBeDisabled();

  // Uploads are refused too: any document may be read by a model.
  await page.goto("/data/documents");
  const chooser = page.waitForEvent("filechooser");
  await explorer(page)
    .getByRole("button", { name: "Upload documents" })
    .click();
  await (await chooser).setFiles([file("notes.md", "# Notes")]);
  await expect(
    page.getByRole("note").filter({
      hasText: "Uploading documents needs an AI provider",
    }),
  ).toBeVisible();

  // A new ontology is still created; its draft waits, and its page says so.
  // Its company step can't research without one, and is skipped.
  await page.goto("/ontology/new");
  await expect(
    page.getByRole("note").filter({
      hasText: "Researching your company needs an AI provider",
    }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Research" })).toBeDisabled();
  await page.getByRole("button", { name: "Skip" }).click();
  await reviewOntology(page, "Returns");
  await expect(
    page.getByRole("note").filter({
      hasText: "Its first draft needs an AI provider",
    }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Create", exact: true }).click();
  await expect(page).toHaveURL(/\/ontology\/ont_\w+$/);
  await expect(
    page.getByText("Returns is created, but its draft didn’t start"),
  ).toBeVisible();
  await expect(
    page.getByText(
      "No AI provider is set up. An owner can choose one in Settings › AI models. What you chose is kept below",
    ),
  ).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Settings › AI models" }),
  ).toHaveAttribute("href", "/settings/ai");

  await page.goto("/ontology/ont_acme_contracts/generate");
  await gate.getByRole("link", { name: "Choose a provider" }).click();
  await expect(page).toHaveURL(/\/settings\/ai$/);
  await expect(
    page.getByText("No AI provider was found.", { exact: false }).first(),
  ).toBeVisible();
  await expect(
    page.getByRole("radio", { name: "Install default" }),
  ).toHaveCount(0);
  // Ollama comes first; the owner chooses Claude.
  await expect(
    page.getByRole("radio", { name: "Ollama", exact: true }),
  ).toBeChecked();
  await page.getByRole("radio", { name: "Claude", exact: true }).check();
  await page.getByLabel("API key").fill("sk-ant-api03-local-0123456789wxyz");
  // Nothing ran before, so nothing to confirm switching from.
  await page.getByRole("button", { name: "Test and save" }).click();
  await expect(page.getByText("AI models now run on Claude.")).toBeVisible();

  await page.goto("/ontology/ont_acme_contracts/generate");
  await expect(gate).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Generate", exact: true }),
  ).toBeEnabled();
});

test("asks again once a provider is chosen after a refusal, and the gate goes", async ({
  page,
  context,
}) => {
  // With Founder off, /ask is the Analyst's page, its composer and all.
  await configure({
    loadStepMs: 200,
    askStepMs: 100,
    aiProbeMs: 300,
    agentEnabled: false,
  });
  await uploadAndLoadContract(page);
  await page.goto("/ask/ont_acme_contracts");
  const first = page.getByRole("form", { name: "Ask a question" });
  await first
    .getByRole("textbox", { name: /^Question/ })
    .fill("Who signed the services agreement?");
  await first.getByRole("button", { name: "Ask", exact: true }).click();
  await expect(page).toHaveURL(/\?thread=q_/);
  await expect(page.getByRole("region", { name: "Answer" })).toBeVisible({
    timeout: 15_000,
  });

  // The install's provider goes: the follow-up is refused, and the
  // setting read again says there is none.
  await configure({ aiDefault: false });
  const follow = page.getByRole("form", { name: "Ask a follow-up" }),
    send = follow.getByRole("button", { name: "Ask", exact: true });
  await follow
    .getByRole("textbox", { name: /^Question/ })
    .fill("And what do they pay?");
  await send.click();
  const gate = page.getByRole("note").filter({
    hasText: "Asking questions needs an AI provider",
  });
  await expect(gate).toBeVisible();
  await expect(send).toBeDisabled();

  // The owner chooses Claude in another tab.
  const other = await context.newPage();
  await other.goto("/settings/ai");
  await other.getByRole("radio", { name: "Claude", exact: true }).check();
  await other.getByLabel("API key").fill("sk-ant-api03-local-0123456789wxyz");
  await other.getByRole("button", { name: "Test and save" }).click();
  await expect(other.getByText("AI models now run on Claude.")).toBeVisible();
  await other.close();

  // This tab reads the setting again once it is shown, and asks; the gate
  // goes with the refusal.
  await expect(async () => {
    await page.evaluate(() =>
      window.dispatchEvent(new Event("visibilitychange")),
    );
    await expect(send).toBeEnabled({ timeout: 1000 });
  }).toPass({ timeout: 20_000 });
  await send.click();
  await expect(
    page.getByRole("article", { name: "Question: And what do they pay?" }),
  ).toBeVisible();
  await expect(gate).toHaveCount(0);
});

// The install's owner continues a draft that stopped early from its page,
// as hosted owners do (tests/e2e/generation-progress.spec.ts).
test("continues a draft that stopped early", async ({ page }) => {
  await configure({ ontologyStepMs: 1500, ontologyStopsEarly: true });
  await page.goto("/ontology/ont_acme_contracts/generate");
  await page.getByLabel("Goal").fill("Billing health");
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  await expect(page).toHaveURL(/\/generations\/gen_/);
  const first = page.url();
  await expect(page.getByText("Stopped early", { exact: true })).toBeVisible({
    timeout: 20_000,
  });
  await expect(
    page.getByText(/It ran out of time, after continuing 2 times\./),
  ).toBeVisible();
  await page.getByRole("button", { name: "Continue", exact: true }).click();
  await expect(page).not.toHaveURL(first);
  await expect(
    page.getByRole("link", { name: "Continues an earlier draft" }),
  ).toHaveAttribute("href", new URL(first).pathname);
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible({
    timeout: 20_000,
  });
});

// On the install's Ollama a question costs nothing: a stop at its limits
// names its steps and time, never dollars.
test("names no dollars for a question on a model counted at no cost", async ({
  page,
}) => {
  await configure({
    aiDefaultKind: "ollama",
    loadStepMs: 200,
    askStepMs: 100,
    askOutcome: "budget_exhausted",
    // A result from before the engine named its cap lists every cap that
    // applies: on a free model, none in dollars.
    askBudgetLimit: null,
    agentEnabled: false,
  });
  await uploadAndLoadContract(page);
  await page.goto("/ask/ont_acme_contracts");
  const form = page.getByRole("form", { name: "Ask a question" });
  await form
    .getByRole("textbox", { name: /^Question/ })
    .fill("Who signed the services agreement?");
  await form.getByRole("button", { name: "Ask", exact: true }).click();
  const stopped = page
    .getByRole("alert")
    .filter({ hasText: "Stopped at its limit" });
  await expect(stopped).toContainText(
    "It used what a question may (40 steps or 299 seconds, or the model’s context window) before it could answer. Ask something narrower.",
    { timeout: 15_000 },
  );
  await expect(
    page.getByRole("article", {
      name: "Question: Who signed the services agreement?",
    }),
  ).not.toContainText("$");
});

test("says so when the API refuses the site's token", async ({ page }) => {
  await configure({ refuseLocalToken: true });
  await page.goto("/data");
  await expect(page.locator("p[role=alert]")).toHaveText(
    "The Foundry API refused this site’s local token. Start both from the same install, with docker compose up -d.",
  );
  await expect(page).toHaveURL(/\/data$/);
  await expect(page.getByRole("button", { name: "Sign out" })).toHaveCount(0);

  await configure({ refuseLocalToken: false });
  await page.getByRole("button", { name: "Retry" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
});

test("names the address it answers when opened on another", async ({
  page,
}) => {
  await page.goto(`http://127.0.0.1:${e2eLocalPorts.app}/`);
  await expect(page.locator("p[role=alert]")).toHaveText(
    `Open Foundry at http://localhost:${e2eLocalPorts.app}: it answers no other address.`,
  );
});

test("answers only the host it was given", async ({ playwright }) => {
  const other = await playwright.request.newContext({
    baseURL: `http://127.0.0.1:${e2eLocalPorts.app}`,
  });
  const res = await other.get("/papi/v1/whoami");
  expect(res.status()).toBe(403);
  expect(await res.json()).toMatchObject({ code: "HOST_REJECTED" });
  await other.dispose();
});

// The GitHub star prompt (src/web/shell/star-prompt.tsx) in a local build,
// once asked for (the third question, then 30 s without input): its button
// has the site star helixdb/helix-foundry with the install's GitHub token
// (/github-star), and opens the repository on GitHub when it can't.
test("stars on GitHub in place with the install's token, else opens it", async ({
  page,
  context,
}) => {
  const REPOSITORY = "https://github.com/helixdb/helix-foundry";
  // This install has no token: the site says to link, stars nothing, and
  // takes no post from another site's page.
  expect(await (await page.request.get("/github-star")).json()).toEqual({
    star: "on_github",
  });
  expect(
    await (
      await page.request.post("/github-star", {
        headers: { origin: `http://localhost:${e2eLocalPorts.app}` },
      })
    ).json(),
  ).toEqual({ starred: false });
  expect(
    (
      await page.request.post("/github-star", {
        headers: { origin: "https://evil.example" },
      })
    ).status(),
  ).toBe(403);

  // From here, GitHub as a token sees it: `star` and `starred`.
  let github = { star: "in_place", starred: true };
  await page.route("**/github-star", (route) =>
    route.fulfill({
      json:
        route.request().method() === "GET"
          ? { star: github.star }
          : { starred: github.starred },
    }),
  );
  await context.route(`${REPOSITORY}**`, (route) =>
    route.fulfill({ contentType: "text/html", body: "<title>GitHub</title>" }),
  );
  await page.clock.install();
  // Only the Analyst's composer counts questions: Founder is off, so /ask is
  // the Analyst's page.
  await configure({ loadStepMs: 200, askStepMs: 100, agentEnabled: false });
  await uploadAndLoadContract(page);
  const prompt = page.getByRole("complementary", {
    name: "Star Helix Foundry",
  });
  const done = () =>
    page.evaluate(() => localStorage.getItem("foundry.star-prompt.done"));
  // A new session two questions in, asking its third.
  const askThird = async (question: string) => {
    await page.evaluate(() => {
      localStorage.removeItem("foundry.star-prompt.done");
      localStorage.setItem("foundry.star-prompt.asked", "2");
    });
    await page.goto("/ask/ont_acme_contracts");
    const form = page.getByRole("form", { name: "Ask a question" });
    await form.getByRole("textbox", { name: /^Question/ }).fill(question);
    await form.getByRole("button", { name: "Ask", exact: true }).click();
    await expect(page).toHaveURL(/\?thread=q_/);
    await expect(page.getByRole("region", { name: "Answer" })).toBeVisible({
      timeout: 20_000,
    });
  };

  // The token has starred it already: nothing asks, ever.
  github = { star: "starred", starred: true };
  await askThird("Who signed the services agreement?");
  await expect.poll(done).toBe("1");
  await page.clock.fastForward(31_000);
  await expect(prompt).toBeHidden();

  // It stars in place, and thanks.
  github = { star: "in_place", starred: true };
  await askThird("When were the invoices issued?");
  await page.clock.fastForward(31_000);
  await prompt.getByRole("button", { name: "Star on GitHub" }).click();
  await expect(prompt.getByRole("status")).toHaveText(
    "Thanks for the star!It really helps Helix Foundry grow.",
  );
  expect(await done()).toBe("1");
  await page.clock.fastForward(5_000);
  await expect(prompt).toBeHidden();

  // GitHub refuses the token: the click opens the repository.
  github = { star: "in_place", starred: false };
  await askThird("How are the invoices doing?");
  await page.clock.fastForward(31_000);
  let opened = context.waitForEvent("page");
  await prompt.getByRole("button", { name: "Star on GitHub" }).click();
  await expect(await opened).toHaveURL(REPOSITORY);
  await expect(prompt).toBeHidden();
  expect(await done()).toBe("1");

  // Refused once the click's activation has run out (5 s), when the
  // browser opens no tab: the button becomes a link to the repository.
  github = { star: "in_place", starred: false };
  await askThird("Who are the customers?");
  await page.clock.fastForward(31_000);
  await page.evaluate(() =>
    Object.defineProperty(navigator, "userActivation", {
      value: { isActive: false, hasBeenActive: true },
      configurable: true,
    }),
  );
  await prompt.getByRole("button", { name: "Star on GitHub" }).click();
  const link = prompt.getByRole("link", { name: "Open GitHub" });
  await expect(link).toHaveAttribute("href", REPOSITORY);
  opened = context.waitForEvent("page");
  await link.click();
  await expect(await opened).toHaveURL(REPOSITORY);
  await expect(prompt).toBeHidden();
  expect(await done()).toBe("1");
});

// Founder on the owner's own subscription (Settings › AI models): new
// threads run on Claude Code through a helper paired with a one-time code,
// whose command the page shows; the dock says where its thread runs, and,
// while no helper runs it, how to start one.

const dockOf = (page: Page) =>
  page.getByRole("complementary", { name: "Founder" });
const assistantPanel = (page: Page) =>
  page
    .locator(".hf-panel")
    .filter({ hasText: "Where new Founder threads run" });

async function openDock(page: Page) {
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .filter({ visible: true })
    .first()
    .click();
  await expect(dockOf(page)).toBeVisible();
}

test("pairs a helper and runs new Founder threads on the owner's Claude subscription", async ({
  page,
}) => {
  await configure({ agentStepMs: 100 });
  await page.goto("/settings/ai");
  const panel = assistantPanel(page);
  await expect(
    panel.getByRole("radio", { name: "Foundry’s AI model" }),
  ).toBeChecked();
  await expect(
    panel.getByRole("radio", { name: "My ChatGPT subscription (Codex)" }),
  ).toBeEnabled();
  // Chosen from the keyboard before any helper runs Claude Code: nothing is
  // saved yet (new threads keep running where they do, so a helper that
  // never starts leaves none unsendable), and the focus stays on it.
  await panel.getByRole("radio", { name: "Foundry’s AI model" }).focus();
  await page.keyboard.press("ArrowDown");
  const claude = panel.getByRole("radio", { name: "My Claude subscription" });
  await expect(claude).toBeChecked();
  await expect(claude).toBeFocused();
  await expect(
    panel.getByText(
      "New threads switch to your Claude subscription once this page sees a helper running Claude Code on your computer. Until then they run on the workspace’s AI model. Pair one, then start it.",
    ),
  ).toBeVisible();
  await expect(
    panel.getByText("Waiting for Claude Code’s helper…"),
  ).toBeVisible();
  await expect(panel.getByText("No helper is paired yet.")).toBeVisible();

  // A one-time code, shown as the command that spends it.
  await panel.getByRole("button", { name: "Pair a helper" }).click();
  const command = panel.getByRole("figure", { name: "Pair command" });
  await expect(command).toContainText(
    "npx -y @helixdb/foundry-agent-host@0.1.1 pair hxp_",
  );
  await expect(
    panel.getByRole("figure", { name: "Install command" }),
  ).toHaveText(/npx -y @helixdb\/foundry-agent-host@0\.1\.1 install/);
  await expect(panel.getByText(/in the next 10 minutes/)).toBeVisible();
  await expect(
    panel.getByText("Waiting for the helper to pair…"),
  ).toBeVisible();
  const code = /pair (hxp_\S+)/.exec(await command.innerText())![1];
  // The helper spends it on the owner's computer; the page sees it paired.
  const paired = await fetch(`${MOCK}/__mock/agent-host/pair`, {
    method: "POST",
    body: JSON.stringify({ code, name: "Ada's Mac" }),
  });
  expect(paired.status).toBe(200);
  await expect(
    page.getByText("Paired Ada's Mac.", { exact: true }),
  ).toBeVisible();
  await expect(command).toHaveCount(0);
  // Pairing starts nothing: the page says how to start it, until it runs.
  const row = panel.getByRole("listitem", { name: "Ada's Mac" });
  await expect(row).toContainText("Not started");
  await expect(
    panel.getByText("Paired Ada's Mac. Now start it on that computer."),
  ).toBeVisible();
  await expect(
    panel.getByRole("figure", { name: "Install command" }),
  ).toHaveText(/npx -y @helixdb\/foundry-agent-host@0\.1\.1 install/);
  await expect(panel.getByRole("figure", { name: "Run command" })).toHaveText(
    /npx -y @helixdb\/foundry-agent-host@0\.1\.1 run/,
  );
  // Left and come back to, the choice still waits for its helper: this
  // browser keeps it.
  await page.goto("/data");
  await page.goto("/settings/ai");
  await expect(claude).toBeChecked();
  await expect(
    panel.getByText("Waiting for Claude Code’s helper…"),
  ).toBeVisible();
  await expect(row).toContainText("Not started");
  const started = await fetch(`${MOCK}/__mock/agent-host/hello`, {
    method: "POST",
    body: JSON.stringify({ host_id: (await paired.json()).host_id }),
  });
  expect(started.status).toBe(200);
  // Its first hello switches new threads to it (that notice takes the place
  // of "Ada's Mac is running.").
  await expect(
    page.getByText("New Founder threads run on your Claude subscription."),
  ).toBeVisible();
  await expect(panel.getByText(/^New threads switch to/)).toHaveCount(0);
  await expect(claude).toBeChecked();
  await expect(
    panel.getByText("Paired Ada's Mac. Now start it on that computer."),
  ).toHaveCount(0);
  await expect(row).toContainText("Running");
  await expect(row).toContainText(
    "Claude Code is signed in on a Max subscription",
  );
  // Never a helper's token.
  await expect(page.getByText(/hxh_|hxr_/)).toHaveCount(0);

  // The dock says where a new thread runs, and runs it there.
  await openDock(page);
  const dock = dockOf(page);
  await expect(dock).toContainText(
    "New threads run on your Claude subscription, through Claude Code on your computer.",
  );
  // It runs on a model Claude Code offers the subscription, at an effort
  // the model takes: the CLI's default unless picked.
  const chip = dock.getByRole("button", { name: /^Model: / });
  await expect(chip).toHaveAccessibleName(
    "Model: Default (Opus). Choose the model Founder runs on",
  );
  await chip.click();
  const menu = page.getByRole("menu", { name: /^Model: / });
  await menu.getByRole("menuitemradio", { name: /^Sonnet/ }).click();
  await chip.click();
  await expect(
    menu.getByRole("menuitemradio", { name: "Default", exact: true }),
  ).toHaveAttribute("aria-checked", "true");
  await menu.getByRole("menuitemradio", { name: /^High/ }).click();
  await expect(chip).toHaveAccessibleName(
    "Model: Sonnet, High effort. Choose the model Founder runs on",
  );
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByText(/^This workspace has \d+ ontolog/)).toBeVisible();
  await expect(
    dock.getByText("On sonnet · High effort", { exact: true }),
  ).toBeVisible();
  await expect(dock).toContainText(
    "This thread runs on your Claude subscription, through Claude Code on your computer.",
  );

  // Revoked, it runs nothing, and no helper is paired: the thread says to
  // pair one (starting it would fail), linking where.
  await row.getByRole("button", { name: "Revoke Ada's Mac" }).click();
  await page
    .getByRole("dialog", { name: "Revoke Ada's Mac?" })
    .getByRole("button", { name: "Revoke helper" })
    .click();
  await expect(page.getByText("Revoked Ada's Mac.")).toBeVisible();
  await expect(row).toHaveCount(0);
  await expect(dock).toContainText(
    "No helper running Claude Code is paired, so this thread can’t be sent. Pair one in Settings › AI models, then start it.",
  );
  await expect(dock.getByRole("figure", { name: "Run command" })).toHaveCount(
    0,
  );
  await expect(
    dock.getByRole("link", { name: "Settings › AI models" }),
  ).toHaveAttribute("href", /\/settings\/ai/);
  await dock.getByRole("textbox", { name: "Message" }).fill("And now?");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByRole("alert")).toHaveText(
    "No helper is paired to run it: pair one in Settings › AI models, start it, then send again.",
  );

  // One click runs new threads on the workspace's AI model again, and this
  // thread goes on there too.
  await dock
    .getByRole("button", { name: "Continue on the workspace’s AI model" })
    .click();
  await expect(
    page.getByText("New Founder threads run on the workspace’s AI model."),
  ).toBeVisible();
  await expect(
    panel.getByRole("radio", { name: "Foundry’s AI model" }),
  ).toBeChecked();
  await expect(dock).not.toContainText("can’t be sent");
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByText(/^This workspace has \d+ ontolog/)).toHaveCount(
    2,
  );
  await expect(dock).not.toContainText("This thread runs on your Claude");
});

test("runs new Founder threads on the owner's Codex once they confirm what it runs with", async ({
  page,
}) => {
  await configure({ agentStepMs: 100 });
  await page.goto("/settings/ai");
  const panel = assistantPanel(page);
  const codex = panel.getByRole("radio", {
    name: "My ChatGPT subscription (Codex)",
  });
  await expect(
    panel.getByText(/It runs with your own Codex setup/),
  ).toBeVisible();

  // Chosen the first time, it says what Codex runs with, to confirm; a
  // cancel chooses nothing. (Clicked, not checked: it stays unchecked until
  // confirmed.)
  await codex.click();
  const confirm = page.getByRole("dialog", {
    name: "Run Founder on your Codex?",
  });
  await expect(confirm).toContainText(
    "Codex runs with your own Codex setup, including your MCP servers, plugins and apps.",
  );
  await expect(confirm).toContainText(
    "Foundry turns off Codex’s shell, sub-agents, web search and image viewer, and declines any command or file change it asks for.",
  );
  await expect(confirm).toContainText(
    "one that doesn’t ask can run in Founder’s turns, even when a document tells the model to call it, and can read or send whatever it reaches.",
  );
  await expect(confirm).toContainText(
    "Founder’s turns count against your ChatGPT plan’s Codex limits.",
  );
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await expect(confirm).toHaveCount(0);
  await expect(
    panel.getByRole("radio", { name: "Foundry’s AI model" }),
  ).toBeChecked();
  await codex.click();
  await confirm.getByRole("button", { name: "Use Codex" }).click();
  // No helper runs Codex yet: chosen, it waits for one and saves nothing,
  // and Keep puts the choice back.
  await expect(codex).toBeChecked();
  const terms = panel.getByRole("region", { name: "What Codex runs with" });
  await expect(terms).toBeVisible();
  await expect(
    panel.getByText(
      /^New threads switch to your ChatGPT subscription once this page sees a helper running Codex on your computer\./,
    ),
  ).toBeVisible();
  await panel.getByRole("button", { name: "Keep Foundry’s AI model" }).click();
  await expect(
    panel.getByRole("radio", { name: "Foundry’s AI model" }),
  ).toBeChecked();
  await expect(terms).toHaveCount(0);
  // Nothing was saved, so it asks again.
  await codex.click();
  await confirm.getByRole("button", { name: "Use Codex" }).click();
  await expect(codex).toBeChecked();

  // A helper of Codex pairs and runs: the owner sees its plan and version.
  await panel.getByRole("button", { name: "Pair a helper" }).click();
  await expect(
    panel.getByText(/On the computer where Claude Code or Codex is signed in/),
  ).toBeVisible();
  const command = panel.getByRole("figure", { name: "Pair command" });
  const code = /pair (hxp_\S+)/.exec(await command.innerText())![1];
  const paired = await fetch(`${MOCK}/__mock/agent-host/pair`, {
    method: "POST",
    body: JSON.stringify({ code, name: "Ada's Mac", runtimes: ["codex"] }),
  });
  await fetch(`${MOCK}/__mock/agent-host/hello`, {
    method: "POST",
    body: JSON.stringify({ host_id: (await paired.json()).host_id }),
  });
  const row = panel.getByRole("listitem", { name: "Ada's Mac" });
  await expect(row).toContainText("Running");
  await expect(row).toContainText(
    "Codex 0.169.0 is signed in on a ChatGPT Plus plan",
  );
  // Its first hello switches new threads to it, confirmed.
  await expect(
    page.getByText("New Founder threads run on your ChatGPT subscription."),
  ).toBeVisible();
  await expect(terms).toContainText("You confirmed this");
  await expect(page.getByText(/hxh_|hxr_/)).toHaveCount(0);

  // The dock runs a new thread on it.
  await openDock(page);
  const dock = dockOf(page);
  await expect(dock).toContainText(
    "New threads run on your ChatGPT subscription, through Codex on your computer.",
  );
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByText(/^This workspace has \d+ ontolog/)).toBeVisible();
  await expect(dock).toContainText(
    "This thread runs on your ChatGPT subscription, through Codex on your computer.",
  );

  // Confirmed once: choosing Codex again asks nothing.
  await panel.getByRole("radio", { name: "Foundry’s AI model" }).check();
  await expect(
    page.getByText("New Founder threads run on the workspace’s AI model."),
  ).toBeVisible();
  await codex.check();
  await expect(confirm).toHaveCount(0);
  await expect(codex).toBeChecked();
});

test("says when a helper's Codex is too old to run Founder", async ({
  page,
}) => {
  await configure({
    agentStepMs: 100,
    agentHosts: [
      { name: "Old laptop", runtimes: ["codex"], codexVersion: "0.150.0" },
    ],
  });
  await page.goto("/settings/ai");
  const panel = assistantPanel(page);
  await panel
    .getByRole("radio", { name: "My ChatGPT subscription (Codex)" })
    .click();
  await page
    .getByRole("dialog", { name: "Run Founder on your Codex?" })
    .getByRole("button", { name: "Use Codex" })
    .click();
  // Chosen while its Codex is too old: it waits for an update, and new
  // threads keep running on the workspace's model meanwhile.
  await expect(
    panel.getByText(
      /^The Codex on Old laptop is 0\.150\.0, older than 0\.169\.0, the oldest Foundry runs\. Update it there/,
    ),
  ).toBeVisible();
  // Chosen while it was current, then downgraded: new threads can't be sent.
  await configure({
    agentHosts: [{ name: "Old laptop", runtimes: ["codex"] }],
  });
  await expect(
    page.getByText("New Founder threads run on your ChatGPT subscription."),
  ).toBeVisible();
  await configure({
    agentHosts: [
      { name: "Old laptop", runtimes: ["codex"], codexVersion: "0.150.0" },
    ],
  });
  await page.reload();
  const row = panel.getByRole("listitem", { name: "Old laptop" });
  await expect(row).toContainText(
    "Codex 0.150.0 is older than 0.169.0, the oldest Foundry runs: on that computer, update it (npm i -g @openai/codex@latest).",
  );
  await expect(
    panel.getByText(
      /The Codex on Old laptop is 0\.150\.0, older than 0\.169\.0, the oldest Foundry runs, so new threads can’t be sent\./,
    ),
  ).toBeVisible();
  await expect(
    panel.getByRole("figure", { name: "Update command" }),
  ).toHaveText(/npm i -g @openai\/codex@latest/);

  await openDock(page);
  const dock = dockOf(page);
  await expect(dock).toContainText(
    "The Codex on Old laptop is 0.150.0, older than 0.169.0, so new threads can’t be sent. Update it there, then send again in a minute:",
  );
  await expect(
    dock.getByRole("figure", { name: "Update command" }),
  ).toBeVisible();
  await dock.getByRole("textbox", { name: "Message" }).fill("Hello");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByRole("alert")).toHaveText(
    "Its helper’s Codex is too old: update it with npm i -g @openai/codex@latest, then send again in a minute.",
  );

  // Updated, the helper says so at its next check, and the message sends.
  await configure({
    agentHosts: [{ name: "Old laptop", runtimes: ["codex"] }],
  });
  await expect(dock).toContainText(
    "New threads run on your ChatGPT subscription, through Codex on your computer.",
  );
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByText(/^This workspace has \d+ ontolog/)).toBeVisible();
});

test("says when a helper's Codex didn't start, not that it is too old", async ({
  page,
}) => {
  const unstarted = {
    name: "Old laptop",
    runtimes: ["codex" as const],
    account: { state: "unknown" },
    codexVersion: "",
  };
  await configure({
    agentHosts: [{ name: "Old laptop", runtimes: ["codex"] }],
  });
  await page.goto("/settings/ai");
  const panel = assistantPanel(page);
  await panel
    .getByRole("radio", { name: "My ChatGPT subscription (Codex)" })
    .click();
  await page
    .getByRole("dialog", { name: "Run Founder on your Codex?" })
    .getByRole("button", { name: "Use Codex" })
    .click();
  await expect(
    page.getByText("New Founder threads run on your ChatGPT subscription."),
  ).toBeVisible();
  // Its Codex stops starting since.
  await configure({ agentHosts: [unstarted] });
  await page.reload();
  const row = panel.getByRole("listitem", { name: "Old laptop" });
  await expect(row).toContainText(
    "Codex didn’t start, so its sign-in is unknown",
  );
  await expect(row).not.toContainText("older than");
  await expect(
    panel.getByText(
      "The Codex on Old laptop didn’t start, so new threads can’t be sent.",
      { exact: false },
    ),
  ).toBeVisible();
  await expect(panel.getByRole("figure", { name: "Check command" })).toHaveText(
    /codex --version/,
  );

  await openDock(page);
  const dock = dockOf(page);
  await expect(dock).toContainText(
    "The Codex on Old laptop didn’t start, so new threads can’t be sent. To see why, run this there:",
  );
  await dock.getByRole("textbox", { name: "Message" }).fill("Hello");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByRole("alert")).toHaveText(
    "Its helper’s Codex didn’t start: run codex --version on that computer to see why, then send again in a minute.",
  );
});

test("asks Founder's questions one at a time in the dock, and a draft's on its page", async ({
  page,
}) => {
  await configure({
    agentStepMs: 100,
    ontologyStepMs: 300,
    ontologyQuestions: true,
  });
  // Founder's own page (/ask, where / opens) has no dock.
  await page.goto("/ontology/ont_acme_contracts");
  await openDock(page);
  const dock = dockOf(page);
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("Help me set up an ontology");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  const asked = dock.getByRole("region", { name: "Questions for you" });
  await expect(asked).toBeVisible({ timeout: 20_000 });
  await asked.getByRole("radio", { name: /^Customer health/ }).click();
  await asked.getByRole("checkbox").first().click();
  await asked.getByRole("button", { name: "Next", exact: true }).click();
  await asked.getByRole("button", { name: "Skip", exact: true }).click();
  await asked.getByRole("button", { name: "Send answers" }).click();
  await expect(
    dock.getByText(/an ontology for Customer health, reading/),
  ).toBeVisible({ timeout: 20_000 });
  // A draft's questions, on its page, as hosted.
  await page.goto("/ontology/ont_acme_contracts/generate");
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  await expect(
    page.getByRole("radiogroup", { name: /^Is a customer/ }),
  ).toBeVisible({ timeout: 15_000 });
});

test("shows nothing of where Founder runs while it is off", async ({
  page,
}) => {
  await configure({ agentEnabled: false });
  const refused = page.waitForResponse(
    (r) => r.url().includes("/foundry/agent/runtime") && r.status() === 400,
  );
  await page.goto("/settings/ai");
  await refused;
  await expect(
    page.getByRole("heading", { name: "Choose where AI runs" }),
  ).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Founder", exact: true }),
  ).toHaveCount(0);
  await expect(assistantPanel(page)).toHaveCount(0);
  await expect(page.getByText("Couldn’t read where Founder runs")).toHaveCount(
    0,
  );
});

test("says how to start a helper that isn't running, and when its Claude Code is signed out", async ({
  page,
}) => {
  await configure({
    agentStepMs: 100,
    agentHosts: [
      { name: "Ada's Mac", runtimes: ["claude_code"], online: false },
      {
        name: "Build box",
        runtimes: ["claude_code"],
        online: false,
        account: { state: "signed_out" },
      },
    ],
  });
  await page.goto("/settings/ai");
  const panel = assistantPanel(page);
  // Helpers show while the workspace's model runs its threads, once paired.
  await expect(
    panel.getByRole("listitem", { name: "Ada's Mac" }),
  ).toContainText("Not running");
  // Chosen while none runs, it waits for one to start.
  await panel.getByRole("radio", { name: "My Claude subscription" }).check();
  await expect(
    panel.getByText(
      "No helper running Claude Code is online. Start it on its computer:",
    ),
  ).toBeVisible();
  await expect(
    panel.getByRole("figure", { name: "Run command" }),
  ).toBeVisible();
  // Started, new threads switch to it; stopped since, they can't be sent.
  await configure({
    agentHosts: [{ name: "Ada's Mac", runtimes: ["claude_code"] }],
  });
  await expect(
    page.getByText("New Founder threads run on your Claude subscription."),
  ).toBeVisible();
  await configure({
    agentHosts: [
      { name: "Ada's Mac", runtimes: ["claude_code"], online: false },
      {
        name: "Build box",
        runtimes: ["claude_code"],
        online: false,
        account: { state: "signed_out" },
      },
    ],
  });
  await page.reload();
  await expect(
    panel.getByText(
      "No helper running Claude Code is online, so new threads can’t be sent. Start it on its computer:",
    ),
  ).toBeVisible();
  await expect(
    panel.getByRole("figure", { name: "Run command" }),
  ).toBeVisible();
  const mac = panel.getByRole("listitem", { name: "Ada's Mac" });
  await expect(mac).toContainText("last seen 1h ago");
  await expect(
    panel.getByRole("listitem", { name: "Build box" }),
  ).toContainText(
    "Claude Code isn’t signed in: on that computer, run claude, then /login.",
  );

  // The dock says so too, and a send is refused with what to run.
  await openDock(page);
  const dock = dockOf(page);
  await expect(dock).toContainText(
    "Claude Code’s helper isn’t running, so new threads can’t be sent.",
  );
  await dock.getByRole("textbox", { name: "Message" }).fill("Hello");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByRole("alert")).toHaveText(
    "Its helper isn’t running on your computer: start it with npx -y @helixdb/foundry-agent-host@0.1.1 run, then send again.",
  );
  await expect(dock.getByRole("textbox", { name: "Message" })).toHaveValue(
    "Hello",
  );

  // Started: the dock sees it within a few seconds, and the message sends;
  // a helper whose Claude Code is signed out fails the turn in Foundry's words.
  await configure({
    agentHosts: [
      {
        name: "Build box",
        runtimes: ["claude_code"],
        account: { state: "signed_out" },
      },
    ],
  });
  await expect(dock).toContainText(
    "New threads run on your Claude subscription, through Claude Code on your computer.",
  );
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock).toContainText(
    "Claude Code isn't signed in on the computer running the helper. Run claude, then /login there, then send your message again.",
  );
});

test("runs new Founder threads on the workspace's AI model again in one click while no helper runs", async ({
  page,
}) => {
  await configure({
    agentStepMs: 100,
    agentHosts: [{ name: "Ada's Mac", runtimes: ["claude_code"] }],
  });
  await page.goto("/settings/ai");
  const panel = assistantPanel(page);
  // Ada's Mac runs Claude Code: chosen, it saves at once.
  await panel.getByRole("radio", { name: "My Claude subscription" }).check();
  await expect(
    page.getByText("New Founder threads run on your Claude subscription."),
  ).toBeVisible();
  // Then it stops.
  await configure({
    agentHosts: [
      { name: "Ada's Mac", runtimes: ["claude_code"], online: false },
    ],
  });
  await page.reload();
  await openDock(page);
  const dock = dockOf(page);
  await expect(dock).toContainText(
    "Claude Code’s helper isn’t running, so new threads can’t be sent.",
  );
  await dock
    .getByRole("button", {
      name: "Run new threads on the workspace’s AI model",
    })
    .click();
  await expect(
    page.getByText("New Founder threads run on the workspace’s AI model."),
  ).toBeVisible();
  await expect(
    panel.getByRole("radio", { name: "Foundry’s AI model" }),
  ).toBeChecked();
  await expect(dock).not.toContainText("can’t be sent");
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await dock.getByRole("button", { name: "Send", exact: true }).click();
  await expect(dock.getByText(/^This workspace has \d+ ontolog/)).toBeVisible();
  await expect(dock).not.toContainText("your Claude subscription");
});

test("makes dashboards, with no public link", async ({ page }) => {
  await page.goto("/dashboards");
  // New dashboard asks Founder for one.
  await page
    .getByRole("main")
    .getByRole("button", { name: "New dashboard" })
    .click();
  await expect(
    page
      .getByRole("complementary", { name: "Founder" })
      .getByRole("textbox", { name: "Message" }),
  ).toHaveValue("Build me a dashboard for: ");
  const { dashboard } = await postToWfe(
    page,
    "/v1/workspaces/ws_acme/foundry/dashboards",
    { name: "Revenue", clientToken: "c-revenue" },
  );
  await page.goto(`/dashboards/${dashboard.id}`);
  await expect(
    page.getByRole("heading", { level: 1, name: "Revenue" }),
  ).toBeVisible();
  // The owner edits, pins and deletes it; a local build publishes nothing.
  await expect(
    page.getByRole("button", { name: "Edit", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Publish", exact: true }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "More actions" }).click();
  await expect(
    page.getByRole("menuitem", { name: "Pin for everyone" }),
  ).toBeVisible();
  // Nor does it serve a public page.
  const shared = await page.request.get("/share/hxd_" + "a".repeat(43));
  expect(shared.status()).toBe(404);
});

test("runs an agent, which notes what it found where it can't email", async ({
  page,
}) => {
  await configure({ agentStepMs: 60, automationStepMs: 100 });
  // The reviews digest is an email and nothing else: this install sends
  // none, so it isn't offered, not even while the list saying so is read.
  // The templates show on the new agent's page where Founder is off.
  await configure({ agentEnabled: false });
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve));
  await page.route(
    (url) => url.pathname.endsWith("/foundry/automations") && !url.search,
    async (route) => {
      await held;
      await route.continue();
    },
  );
  await page.goto("/agents");
  await expect(page).toHaveURL(/\/agents\/new$/);
  const templates = page.getByRole("list", { name: "Templates" });
  const digest = templates.getByRole("link", {
    name: /^Email me when reviews wait/,
  });
  await expect(
    templates.getByRole("link", { name: /^Weekly summary/ }),
  ).toBeVisible();
  expect(await digest.count()).toBe(0);
  const listed = page.waitForResponse(
    (r) => r.url().endsWith("/foundry/automations") && r.ok(),
  );
  release();
  await listed;
  await expect(digest).toHaveCount(0);
  // With Founder on, a new one starts with Founder here too, or from
  // scratch.
  await configure({ agentEnabled: true });
  await page.reload();
  await expect(
    page.getByRole("heading", { name: "What should happen?" }),
  ).toBeVisible();
  await page.getByRole("link", { name: "Start from scratch" }).click();
  await page
    .getByRole("textbox", { name: "Name" })
    .fill("Count the ontologies");
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Ask Founder" }).click();
  await page
    .getByLabel("What should it do?")
    .fill("How many ontologies are there?");
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Email me" }).click();
  const inspector = page.getByRole("complementary", { name: "Inspector" });
  await page.getByRole("button", { name: "Review and save" }).click();
  await expect(
    page
      .getByRole("dialog", { name: "Review what runs unattended" })
      .locator(".au-sentence"),
  ).toHaveText(
    "When you run it, ask Founder: “How many ontologies are there?”, then note what it found in the run (this Foundry sends no email).",
  );
  await page.getByRole("button", { name: "Save and turn on" }).click();
  await page.getByRole("button", { name: "Run now" }).click();
  await expect(
    inspector
      .locator(".au-summary-head")
      .getByText("Succeeded", { exact: true }),
  ).toBeVisible({ timeout: 20_000 });
  const steps = page.getByRole("list", { name: "What each step did" });
  await expect(steps.getByRole("listitem").nth(1)).toContainText("Count: 3");
  await expect(steps.getByRole("listitem").nth(2)).toContainText(
    "Not emailed: this install sends no email.",
  );
});

test("says a first draft is emailed once the install has SMTP", async ({
  page,
}) => {
  // Whoami (the install's directory) says it emails, read before the shell
  // opens, so the wizard never says otherwise first, and whether or not
  // agents are on.
  await configure({ localMail: true, automationsDisabled: true });
  await createGlobex(page);
  await page.getByRole("button", { name: "Set up here" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  const chooser = page.waitForEvent("filechooser");
  await page.getByRole("button", { name: "Upload documents" }).click();
  await (
    await chooser
  ).setFiles([file("renewals.md", "# Renewals\n\nGlobex renews every March.")]);
  await expect(uploadCard(page, "renewals.md")).toContainText("Uploaded");
  await page.getByRole("button", { name: "Continue" }).click();
  await page.getByRole("button", { name: "Skip" }).click();
  await expect(
    page.getByText(
      "Foundry creates it, its agent drafts it, then Foundry loads it and emails you.",
      { exact: true },
    ),
  ).toBeVisible();
});

test("emails what an agent found once the install has SMTP", async ({
  page,
}) => {
  await configure({
    agentEnabled: false,
    agentStepMs: 60,
    automationStepMs: 100,
    localMail: true,
  });
  // The reviews digest is offered again: the list says this install sends
  // email.
  await page.goto("/agents");
  await expect(page).toHaveURL(/\/agents\/new$/);
  await expect(
    page
      .getByRole("list", { name: "Templates" })
      .getByRole("link", { name: /^Email me when reviews wait/ }),
  ).toBeVisible();
  await configure({ agentEnabled: true });
  await page.goto("/agents/new?template=blank");
  await page
    .getByRole("textbox", { name: "Name" })
    .fill("Count the ontologies");
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Ask Founder" }).click();
  await page
    .getByLabel("What should it do?")
    .fill("How many ontologies are there?");
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Email me" }).click();
  await page.getByRole("button", { name: "Review and save" }).click();
  await expect(
    page
      .getByRole("dialog", { name: "Review what runs unattended" })
      .locator(".au-sentence"),
  ).toHaveText(
    "When you run it, ask Founder: “How many ontologies are there?”, then email you what it found.",
  );
  await page.getByRole("button", { name: "Save and turn on" }).click();
  await page.getByRole("button", { name: "Run now" }).click();
  const inspector = page.getByRole("complementary", { name: "Inspector" });
  await expect(
    inspector
      .locator(".au-summary-head")
      .getByText("Succeeded", { exact: true }),
  ).toBeVisible({ timeout: 20_000 });
  await expect(
    page
      .getByRole("list", { name: "What each step did" })
      .getByRole("listitem")
      .nth(2),
  ).toContainText("Emailed its owner.");
});

test("records how much an ontology helped an agent, as a hosted Foundry does", async ({
  page,
}) => {
  await configure({ agentStepMs: 40, automationStepMs: 100, loadStepMs: 100 });
  await uploadAndLoadContract(page);
  await page.goto("/agents/new?template=blank");
  await page.getByRole("textbox", { name: "Name" }).fill("Invoice check");
  await page.getByRole("button", { name: "Add step" }).click();
  await page.getByRole("menuitem", { name: "Ask Founder" }).click();
  await page
    .getByLabel("What should it do?")
    .fill("How many invoices does Customer contracts hold?");
  await page.getByRole("button", { name: "Review and save" }).click();
  await page.getByRole("button", { name: "Save and turn on" }).click();
  await page.getByRole("button", { name: "Run now" }).click();
  const inspector = page.getByRole("complementary", { name: "Inspector" });
  await expect(
    inspector
      .locator(".au-summary-head")
      .getByText("Succeeded", { exact: true }),
  ).toBeVisible({ timeout: 20_000 });
  const helped = inspector.getByRole("region", {
    name: "How much each ontology helped",
  });
  await expect(helped.getByText("Helpful", { exact: true })).toBeVisible({
    timeout: 15_000,
  });
  await helped
    .getByRole("link", { name: "Customer contracts: its run" })
    .click();
  await expect(
    page.getByRole("note").filter({ hasText: "Made by the Foundry agent" }),
  ).toContainText("Invoice check");
});

test("reloads a subgraph of the current load in place", async ({ page }) => {
  await configure({
    reloadFixture: true,
    tablesBehind: { billing: 1 },
    loadStepMs: 300,
  });
  await page.goto("/ontology/ont_acme_areas#loads");
  const grid = page.getByRole("grid", {
    name: "Subgraphs of the current load",
  });
  const billing = grid.getByRole("row").filter({
    has: page.locator('[aria-colindex="1"]').getByText("billing", {
      exact: true,
    }),
  });
  await expect(billing).toContainText("1 table synced since");
  await page.getByRole("button", { name: "Reload billing" }).click();
  const dialog = page.getByRole("dialog", { name: "Reload subgraphs of v3?" });
  await expect(
    dialog.getByRole("checkbox", { name: /^billing\b/ }),
  ).toBeChecked();
  await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();
  await expect(billing.locator('[aria-colindex="2"]')).toContainText(
    "Up to date",
    { timeout: 20_000 },
  );
});

test("names what a plan of subgraphs costs and the ceiling a person gives it", async ({
  page,
}) => {
  await configure({ reloadFixture: true, ontologyStepMs: 300 });
  await page.goto(
    "/ontology/ont_acme_areas/generate?mode=redraft&subgraph=core",
  );
  await page
    .getByRole("checkbox", { name: "Then redraft the subgraphs that use it" })
    .check();
  await page.getByRole("button", { name: "Plan the redraft" }).click();
  await expect(page.getByText(/^About \$[\d.]+ and /)).toBeVisible();
  await page.getByLabel("Stop for review after core").uncheck();

  // A ceiling that isn't an amount keeps it from starting.
  const confirm = page.getByRole("button", { name: "Confirm" });
  await page.getByLabel("Ceiling").fill("lots");
  await expect(
    page.getByText("Enter an amount in dollars, above $0."),
  ).toBeVisible();
  await expect(confirm).toBeDisabled();
  await page.getByLabel("Ceiling").fill("0.10");
  await confirm.click();

  // Its first step spent more than the ceiling: it waits to be raised.
  await expect(page.getByText(/^Reached the \$0\.10 ceiling\./)).toBeVisible({
    timeout: 20_000,
  });
  const raise = page.getByLabel("New ceiling");
  await raise.fill("0.05");
  await expect(
    page.getByText(/^Above the \$[\d.]+ spent so far\.$/),
  ).toBeVisible();
  const go = page.getByRole("button", { name: "Raise and continue" });
  await expect(go).toBeDisabled();
  await raise.fill("2");
  await go.click();
  await expect(page.getByText("Every subgraph is drafted")).toBeVisible({
    timeout: 20_000,
  });
});

test("sets no usage limit: hosted's counts go past, and nothing names a month's dollars", async ({
  page,
}) => {
  await configure({ loadStepMs: 100, askStepMs: 10 });
  await page.goto("/data/documents");
  // Hosted holds 20 sets, and reads 200 questions an hour.
  for (let i = 0; i < 20; i++)
    await postToWfe(page, "/v1/workspaces/ws_acme/foundry/document-sets", {
      name: `Set ${i}`,
    });
  await explorer(page).getByRole("button", { name: "New set" }).click();
  const naming = page.getByRole("dialog", { name: "New document set" });
  await naming.getByLabel("Name").fill("Twenty-second");
  await naming.getByRole("button", { name: "Create set" }).click();
  await expect(
    explorer(page).getByRole("treeitem", { name: /^Twenty-second/ }),
  ).toBeVisible();

  // The Load dialog says one load's cap is the install's, and no dollars.
  await makeContractsCurrent(page);
  await page.goto("/ontology/ont_acme_contracts?new-load=1");
  const load = page.getByRole("dialog", { name: /^Load/ });
  await expect(load).toContainText(
    "Foundry sets no monthly limit; one load stops at the cap in your install’s settings (FOUNDRY_LOAD_MAX_USD).",
  );
  await expect(load).toContainText("Any number of uploaded documents");
  await expect(load).not.toContainText("$");
  await load.getByRole("button", { name: /^Load/ }).click();
  await expect(page).toHaveURL(/\/loads\/load_/);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 20_000 });
  for (let i = 0; i < 205; i++)
    await postToWfe(
      page,
      "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts/questions",
      { question: "Which invoices are unpaid?", clientToken: `q${i}` },
    );
});

test("drafts from any number of tables", async ({ page }) => {
  await page.route(
    /\/papi\/v1\/workspaces\/ws_acme\/foundry\/connectors$/,
    async (route) => {
      if (route.request().method() !== "GET") return route.continue();
      const res = await route.fetch(),
        json = await res.json();
      json.connectors.push({
        ...json.connectors.find(
          (c: { id: string }) => c.id === "conn_acme_shop",
        ),
        id: "conn_e2e_warehouse",
        name: "Warehouse",
        tables: Array.from({ length: 210 }, (_, i) => ({
          name: `public.t${i + 1}`,
          rowCount: "10",
        })),
      });
      await route.fulfill({ response: res, json });
    },
  );
  await page.goto("/ontology/ont_acme_contracts/generate");
  await expect(page.locator(".on-table-count")).toHaveText(/^2\d\d tables$/);
  await expect(page.locator(".on-table-count")).not.toHaveClass(/is-over/);
  await expect(
    page.getByRole("button", { name: "Generate", exact: true }),
  ).toBeEnabled();
});
