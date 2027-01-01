import { join } from "node:path";
import type { Page } from "@playwright/test";
import type { PlanKnob } from "../../mock/routes/billing";
import {
  CONTRACT,
  dataTree,
  expect,
  file,
  loadVersion3,
  makeContractsCurrent,
  mock,
  openAdvanced,
  postToWfe,
  signIn,
  signInToNewWorkspace,
  splitAndLoad,
  test,
  uploadInData,
} from "./support/mock";

// Every main page in both themes: a screenshot of each for review, saved in
// test-results/themes/<page>.<theme>.png, and a check that its text keeps
// WCAG AA contrast against what it sits on. The theme is switched in place,
// as the account menu does, so what draws its own colors must follow.

const O = "/ontology/ont_acme_contracts",
  X = "/explore/ont_acme_contracts";
const THEMES = ["light", "dark"] as const;

/**
 * Text whose color is under 4.5:1 (3:1 when large) against the backgrounds
 * under it. Hidden, screen-reader-only, disabled and decorative text is left
 * out, and so is text over a canvas, an image or a gradient, whose
 * background the page can't read.
 */
function lowContrastText() {
  const parse = (c: string) => {
    const m = /rgba?\(([^)]+)\)/.exec(c);
    if (!m) return null;
    const p = m[1]
      .split(/[\s,/]+/)
      .filter(Boolean)
      .map(Number);
    return [p[0], p[1], p[2], p[3] ?? 1];
  };
  const channel = (v: number) =>
    (v /= 255) <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
  const luminance = (c: number[]) =>
    0.2126 * channel(c[0]) + 0.7152 * channel(c[1]) + 0.0722 * channel(c[2]);
  const over = (top: number[], under: number[]) =>
    [0, 1, 2].map((i) => top[i] * top[3] + under[i] * (1 - top[3]));
  const failures: string[] = [];
  for (const el of document.querySelectorAll<HTMLElement>("body *")) {
    const own = [...el.childNodes].some(
      (n) => n.nodeType === Node.TEXT_NODE && n.textContent!.trim(),
    );
    if (
      !own ||
      el.closest(
        "[aria-hidden=true], :disabled, [aria-disabled=true], svg, option",
      )
    )
      continue;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 1 || rect.height <= 1) continue;
    const style = getComputedStyle(el);
    if (style.visibility !== "visible") continue;
    // The backgrounds under the text, down to the first opaque one.
    const layers: number[][] = [];
    let unknown = false;
    for (let e: HTMLElement | null = el; e; e = e.parentElement) {
      const s = getComputedStyle(e);
      if (Number(s.opacity) < 1) unknown = true;
      if (s.backgroundImage !== "none") unknown = true;
      const bg = parse(s.backgroundColor);
      if (bg && bg[3] > 0) layers.push(bg);
      if (bg && bg[3] >= 1) break;
    }
    if (unknown || !layers.length || layers.at(-1)![3] < 1) continue;
    const ground = layers
      .reverse()
      .reduce((under, top) => over(top, under), [0, 0, 0]);
    const fg = parse(style.color);
    if (!fg) continue;
    const ink = over(fg, ground);
    const [hi, lo] = [luminance(ink), luminance(ground)].sort((a, b) => b - a);
    const ratio = (hi + 0.05) / (lo + 0.05);
    const size = parseFloat(style.fontSize),
      bold = Number(style.fontWeight) >= 700;
    const needed = size >= 24 || (size >= 18.66 && bold) ? 3 : 4.5;
    if (ratio < needed)
      failures.push(
        `"${el.textContent!.trim().slice(0, 40)}" ${style.color} on rgb(${ground.map(Math.round)}): ${ratio.toFixed(2)}`,
      );
  }
  return failures;
}

async function settle(page: Page) {
  await page.waitForLoadState("networkidle");
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0);
}

test("every main page in both themes", async ({ page }, info) => {
  test.setTimeout(240_000);
  // Animations off: what is checked is where they end.
  await page.emulateMedia({ reducedMotion: "reduce", colorScheme: "light" });
  await mock.configure({ loadStepMs: 100, askStepMs: 100, agentStepMs: 100 });
  const failures: string[] = [];
  const shoot = async (name: string) => {
    // The page scrolls no further than the shell: nothing hidden, clipped
    // or moved (a screen reader's table, a rolling number's strip) may
    // stretch it, or the sticky sidebars ride away with the shell.
    const past = await page.evaluate(() => {
      const shell = document.querySelector(".hf-shell");
      if (!shell) return null;
      const end = shell.getBoundingClientRect().bottom + scrollY;
      if (document.documentElement.scrollHeight <= Math.ceil(end) + 1)
        return null;
      let far: Element | null = null,
        bottom = end;
      for (const e of document.querySelectorAll("body *")) {
        const b = e.getBoundingClientRect().bottom + scrollY;
        if (b > bottom) [far, bottom] = [e, b];
      }
      return `${Math.round(bottom - end)}px by ${far?.tagName.toLowerCase()}.${String(far?.className).replaceAll(" ", ".")}`;
    });
    if (past) failures.push(`${name}: scrolls past the shell, ${past}`);
    for (const theme of THEMES) {
      await page.evaluate((t) => {
        localStorage.setItem("foundry.theme", t);
        document.documentElement.dataset.theme = t;
      }, theme);
      // A frame for the canvas and the components that follow the theme.
      await page.evaluate(
        () => new Promise((done) => requestAnimationFrame(() => done(null))),
      );
      await page.screenshot({
        path: join(info.project.outputDir, "themes", `${name}.${theme}.png`),
        fullPage: true,
      });
      for (const failure of await page.evaluate(lowContrastText))
        failures.push(`${name} (${theme}): ${failure}`);
    }
  };
  const visit = async (name: string, path: string) => {
    await page.goto(path);
    await settle(page);
    await shoot(name);
  };

  await visit("sign-in", "/login");
  await visit("sign-in-error", "/login?error=missing_flow_cookie");
  await signIn(page);

  // A current agent draft, a document and a load, so every page has data.
  await makeContractsCurrent(page);
  await uploadInData(page, [file("contract.md", CONTRACT)]);
  await loadVersion3(page);
  const load = new URL(page.url()).pathname;

  await visit("data", "/data");
  await visit("data-databases", "/data/databases");
  await visit("data-documents", "/data/documents");
  await visit("data-connection", "/data/connections/conn_acme_stripe");
  await visit(
    "data-table",
    "/data/connections/conn_acme_stripe/tables/customers",
  );
  await page.goto("/data/documents");
  await dataTree(page).getByRole("link", { name: "contract.md" }).click();
  await expect(page.getByLabel("Document text")).toBeVisible();
  await settle(page);
  await shoot("data-document");
  await visit("data-add", "/data/new");
  await page.getByRole("link", { name: "PostgreSQL", exact: true }).click();
  await expect(page.getByLabel("Host", { exact: true })).toBeVisible();
  await settle(page);
  await shoot("data-add-postgres");

  await visit("ontologies", "/ontology");
  await visit("ontology-new", "/ontology/new");
  // Its company researched: the company, its pages, and its first question
  // with its guess and chips.
  await page.getByLabel("Company website").fill("globex.com");
  await page.getByRole("button", { name: "Research" }).click();
  await expect(page.locator(".on-focus-count")).toBeVisible();
  await settle(page);
  await shoot("ontology-new-company");
  await page.goto("/ontology/new?step=review");
  await openAdvanced(page);
  await settle(page);
  await shoot("ontology-new-review");
  await visit("ontology-schema", O);
  await visit("versions", `${O}#versions`);
  await visit("version-agent", `${O}/versions/ver_seed_2`);
  await visit("version-agent-types", `${O}/versions/ver_seed_2?tab=types`);
  await visit("version-foundry", `${O}/versions/ver_seed_1`);
  await visit("generation", `${O}/generations/gen_seed_4`);
  await visit("generate", `${O}/generate`);
  await visit("loads", `${O}#loads`);
  await visit("load", load);

  await visit("connections", `${O}/connections`);
  await page.getByRole("link", { name: "contract.md" }).first().click();
  await settle(page);
  await shoot("document");

  await page.goto(X);
  await expect(
    page.getByRole("application", { name: /^Graph of contracts: [1-9]/ }),
  ).toBeVisible({ timeout: 30_000 });
  await settle(page);
  await shoot("explorer");

  await visit("records", `${X}/records?type=Customer`);
  await page
    .getByRole("grid", { name: "Customer records" })
    .getByRole("row")
    .nth(1)
    .click();
  await shoot("records-drawer");
  await page.getByRole("link", { name: "Open its page" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(
    "Globex Corporation",
  );
  await settle(page);
  await shoot("entity");

  // Founder's page: a new chat, then a chat with the Analyst's answer
  // inline, then that answer's Analyst thread, read only.
  await visit("ask", "/ask/ont_acme_contracts");
  const form = page
    .getByRole("main")
    .getByRole("form", { name: "Message Founder" });
  await form
    .getByRole("textbox", { name: "Message" })
    .fill("Which customers have unpaid or overdue invoices?");
  await form.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.getByRole("region", { name: "Answer" })).toBeVisible({
    timeout: 20_000,
  });
  await expect(
    page.getByText(
      "That's the answer, from the current load of Customer contracts.",
    ),
  ).toBeVisible({ timeout: 20_000 });
  await settle(page);
  await shoot("ask-thread");
  await page.getByRole("link", { name: "Open the full answer" }).click();
  await expect(page).toHaveURL(/\?thread=/);
  await expect(page.getByRole("region", { name: "Answer" })).toBeVisible();
  await settle(page);
  await shoot("ask-analyst-thread");

  // Founder's dock (Founder's page has none), with an answer and its step
  // opened.
  await page.goto(O);
  await expect(
    page.getByRole("button", { name: "Founder side chat", exact: true }),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+j");
  const dock = page.getByRole("complementary", { name: "Founder" });
  await dock
    .getByRole("textbox", { name: "Message" })
    .fill("What ontologies do I have?");
  await dock.getByRole("textbox", { name: "Message" }).press("Enter");
  await expect(dock.getByText(/^This workspace has \d+ ontolog/)).toBeVisible({
    timeout: 20_000,
  });
  // The dock holds the page's thread: its newest step, its steps opened once
  // the turn ended and they closed (while it runs they're a rail, open). The
  // thread's earlier turns have steps too, so everything is read in this
  // turn's reply, the last.
  const reply = dock.locator(".ag-msg--agent").last();
  await expect(reply.getByText(/^Answered in /)).toBeVisible();
  await reply.locator("summary.ag-work-head").click();
  await reply.getByText("Listed the ontologies").click();
  await settle(page);
  await shoot("assistant");
  await page.keyboard.press("ControlOrMeta+j");

  // Agents: a new one's conversation, a template's draft on the canvas, one
  // with a run (on the canvas, the Timeline and a Founder step's
  // Workbench), its settings, the Board.
  await mock.configure({ automationStepMs: 100, agentStepMs: 60 });
  await visit("automation-new-chat", "/agents/new");
  await visit("automation-new", "/agents/new?template=check-documents");
  const A = "/v1/workspaces/ws_acme/foundry/automations";
  const made = (
    await postToWfe(page, A, {
      name: "Morning summary",
      clientToken: "theme",
      specJson: JSON.stringify({
        v: 1,
        nodes: [
          {
            id: "start",
            kind: "trigger",
            config: { kind: "manual" },
            position: { x: 0, y: 0 },
          },
          {
            id: "ask",
            kind: "assistant",
            config: { instruction: "Summarise overdue invoices." },
            position: { x: 0, y: 150 },
          },
          {
            id: "tell",
            kind: "notify",
            config: { message: "Summary" },
            position: { x: 0, y: 300 },
          },
        ],
        edges: [
          { from: "start", to: "ask" },
          { from: "ask", to: "tell" },
        ],
      }),
    })
  ).automation;
  await visit("automation-unapproved", `/agents/${made.id}`);
  await postToWfe(page, `${A}/${made.id}:approve`, {
    expectedRevision: made.revision,
  });
  const ran = (
    await postToWfe(page, `${A}/${made.id}:run`, { clientToken: "theme" })
  ).run;
  await page.goto(`/agents/${made.id}/runs/${ran.id}`);
  await expect(
    page.getByRole("main").getByText("Succeeded", { exact: true }).first(),
  ).toBeVisible({ timeout: 20_000 });
  await settle(page);
  await shoot("automation-run");
  // The run on its Timeline, its Founder step on the Workbench.
  await visit(
    "automation-run-timeline",
    `/agents/${made.id}/runs/${ran.id}?view=timeline`,
  );
  await page
    .getByRole("region", { name: "Timeline" })
    .getByRole("button", { name: /^Ask Founder/ })
    .click();
  await expect(page.locator(".au-workbench")).toBeVisible();
  await settle(page);
  await shoot("automation-run-workbench");
  await visit("automation", `/agents/${made.id}`);
  await visit("automation-settings", `/agents/${made.id}?tab=settings`);
  // /agents opens a new one's page, the agents listed in the sidebar; their
  // runs of the last days are Settings › Observability's.
  await visit("automations", "/agents");
  await visit("observability", "/settings/observability");

  await visit("settings", "/settings");
  await visit("appearance", "/settings/appearance");
  await visit("threads-settings", "/settings/threads");
  await visit("usage", "/settings/usage");
  await visit("limits", "/settings/limits");
  await visit("members", "/settings/members");
  await visit("security", "/settings/security");
  await page
    .getByRole("grid", { name: "Audit log" })
    .locator('[role=row][aria-rowindex="2"]')
    .click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await shoot("audit-event");
  await page.keyboard.press("Escape");
  await visit("access", "/settings/access?tab=people");
  await page.getByRole("button", { name: "Sources for Eve Adler" }).click();
  await shoot("access-sources");
  await page.keyboard.press("Escape");
  // Granting by subgraph: billing picked alone, so it says what it misses.
  await mock.configure({ subgraphFixture: true });
  await page.goto("/settings/access?tab=people");
  await page.getByRole("button", { name: "Sources for Eve Adler" }).click();
  await page
    .getByRole("region", { name: "Subgraphs of Contracts by area" })
    .getByRole("checkbox", { name: /^billing\b/ })
    .check();
  await expect(page.getByText("Billing uses core")).toBeVisible();
  await shoot("access-subgraphs");
  await page.keyboard.press("Escape");
  await visit("slack", "/data/slack");
  // Helix's Slack app added, lacking new permissions, with a Slack
  // connection through it, its callouts, and the form binding one.
  await page.getByRole("button", { name: "Add to Slack" }).click();
  await page.waitForURL(/\/mock\/slack\/authorize\?/);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(page).toHaveURL(/\/data\/slack$/);
  await visit("slack-data-form", "/data?add=slack");
  const slackConnection = (
    await postToWfe(page, "/v1/workspaces/ws_acme/foundry/connectors", {
      name: "Acme Slack",
      config: { slack: { historyDays: 30, helixApp: { noticeVersion: 1 } } },
    })
  ).connector.id;
  await mock.configure({
    slackScopesOld: true,
    slackEventsLimited: true,
    slackLossyDays: 2,
  });
  await visit("slack-installed", "/data/slack");
  // The shared bot, its key refused: the mode cards and its error.
  await page.getByRole("radio", { name: "Shared bot" }).check();
  await page
    .getByRole("dialog", { name: /^Turn on the shared bot/ })
    .getByRole("button", { name: "Turn on" })
    .click();
  await expect(page.getByRole("heading", { name: "Shared bot" })).toBeVisible();
  await mock.configure({ slackBotBroken: true });
  await visit("slack-bot", "/data/slack");
  await visit("slack-connection", `/data/connections/${slackConnection}`);
  // A Foundry on someone's computer asking to be linked through Helix's relay.
  await visit(
    "relay-link",
    `/relay/link?${new URLSearchParams({
      state: "s".repeat(16),
      code_challenge: "c".repeat(43),
      redirect_uri: "http://localhost:3999/settings/slack",
      name: "Ada’s laptop",
    })}`,
  );
  // A partner app asking to read the workspace, then the apps connected.
  await mock.configure({ partnerAppInstalled: true });
  await visit(
    "partner-authorize",
    `/oauth/authorize#${new URLSearchParams({
      client_id: "hlxpc_" + "northwind-insights".padEnd(43, "0"),
      redirect_uri: "https://northwind.example/helix/callback",
      scope: "foundry.read foundry.ask",
      state: "partner-state",
      code_challenge: "c".repeat(43),
    })}`,
  );
  await visit("connected-apps", "/settings/apps");
  await visit("billing", "/settings/billing");
  await page.getByRole("button", { name: "Switch to Max" }).click();
  await shoot("billing-switch");
  await page.keyboard.press("Escape");

  // A trial in its last days, then over: the plan page, what replaces the
  // pages that start work and Founder's composer, and an action refused.
  const putPlan = (foundryPlans: Record<string, PlanKnob>) =>
    mock.configure({ foundryPlans });
  await putPlan({ ws_acme: { trial: { endsInDays: 2.5 } } });
  await visit("billing-trial", "/settings/billing");
  await page.getByRole("button", { name: "Add a card" }).click();
  await shoot("billing-add-card");
  await page.keyboard.press("Escape");
  await putPlan({ ws_acme: { ended: "trial" } });
  await visit("billing-ended", "/settings/billing");
  await visit("plan-ended", "/ontology/new");
  await visit("plan-ended-ask", "/ask/ont_acme_contracts");
  await page.goto("/data/connections/conn_acme_stripe");
  await page.getByRole("button", { name: "Sync now" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await shoot("plan-ended-refused");
  await page.keyboard.press("Escape");
  // Paid again, for what follows.
  await mock.configure({ checkoutCardOnFile: true });
  await postToWfe(page, "/v1/foundry/plan:checkout", {
    workspaceId: "ws_acme",
    clientToken: "themes",
  });

  // An ontology split into subgraphs: a version's Subgraphs tab, and its
  // split editor.
  await mock.configure({ subgraphFixture: true });
  const areas = "/ontology/ont_acme_areas/versions/ver_areas_2";
  await visit("version-subgraphs", `${areas}?tab=subgraphs`);
  await page.getByRole("button", { name: "Edit split" }).click();
  await expect(page).toHaveURL(/[?&]split=edit/);
  await settle(page);
  await shoot("version-split-editor");

  // A subgraph plan over that split: proposed, then running its one
  // subgraph's step, which takes long enough to be seen.
  const plans =
    "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_areas/plans";
  const { plan } = await postToWfe(page, plans, {
    plan: {
      goal: "Refunds.",
      entries: [
        {
          name: "refunds",
          description: "Refunds of invoices.",
          uses: ["core"],
          sources: [
            { table: { connectorId: "conn_acme_stripe", table: "refunds" } },
          ],
          mode: "draft",
        },
      ],
    },
  });
  const planPage = `/ontology/ont_acme_areas/plans/${plan.id}`;
  await visit("plan-proposed", planPage);
  await mock.configure({ planStepMs: 600_000 });
  await postToWfe(page, `${plans}/${plan.id}:run`, {
    revision: plan.revision,
    confirm: {},
  });
  await page.goto(planPage);
  await expect(page.getByText("Drafting subgraphs")).toBeVisible();
  await settle(page);
  await shoot("plan-running");
  // Cancelled, so its step and the dock leave the pages after it alone.
  const running = (
    await (await page.request.get(`/papi${plans}/${plan.id}`)).json()
  ).plan;
  await postToWfe(page, `${plans}/${plan.id}:run`, {
    revision: running.revision,
    cancel: {},
  });

  // That split loaded in full: the current load's subgraphs on the
  // overview's Loads, one behind, and the Load dialog's Reload subgraphs
  // opened from its row.
  await splitAndLoad();
  await mock.configure({ tablesBehind: { billing: 1 } });
  await page.goto("/ontology/ont_acme_areas#loads");
  await expect(
    page.getByRole("heading", { name: "Subgraphs of the current load" }),
  ).toBeVisible();
  await settle(page);
  await shoot("loads-subgraphs");
  await page.getByRole("button", { name: "Reload billing" }).click();
  await expect(page.getByRole("checkbox", { name: /^billing / })).toBeChecked();
  await shoot("load-dialog-reload");
  await page.keyboard.press("Escape");

  await visit("palette", "/");
  await page.keyboard.press("ControlOrMeta+k");
  await page
    .getByRole("dialog", { name: "Search your workspace" })
    .getByRole("combobox")
    .fill("theme");
  await shoot("palette");
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Account" }).click();
  await shoot("account-menu");
  await page.keyboard.press("Escape");

  // A staged load: the Load dialog's option, its row on the Loads list
  // with its menu, and its review cards, read only.
  await page.goto(`${O}#loads`);
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  await page
    .getByRole("checkbox", {
      name: /Keep serving the current load until I make this one current/,
    })
    .check();
  await shoot("load-dialog-staged");
  await page
    .getByRole("dialog", { name: "Stage version 3 into contracts?" })
    .getByRole("button", { name: "Stage", exact: true })
    .click();
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 20_000 });
  const staged = new URL(page.url()).pathname.split("/").pop()!;
  await visit("loads-staged", `${O}#loads`);
  await page
    .getByRole("grid", { name: "Loads" })
    .getByRole("row")
    .filter({ has: page.locator(`a[href$="/loads/${staged}"]`) })
    .getByRole("button", { name: "More actions for v3" })
    .click();
  await shoot("loads-staged-menu");
  await page.getByRole("menuitem", { name: "Make current" }).click();
  await expect(
    page.getByRole("dialog", { name: "Make the staged v3 current?" }),
  ).toBeVisible();
  await shoot("loads-staged-promote");
  await page.keyboard.press("Escape");
  await visit("review-staged", `${O}/review?load=${staged}`);
  await expect(
    page.getByText("Make the staged load current to settle these."),
  ).toBeVisible();
  await shoot("review-staged");

  // A new workspace's onboarding, Get started: its two cards and the
  // sample's link. Off the page first: signed out, its next read would send
  // it to sign in and back to itself.
  await page.goto("about:blank");
  await page.context().clearCookies();
  await signInToNewWorkspace(page);
  await settle(page);
  await shoot("get-started");

  expect(failures).toEqual([]);
});
