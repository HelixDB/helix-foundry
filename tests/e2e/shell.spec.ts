import type { Locator, Page } from "@playwright/test";
import {
  choose,
  createFirstOntology,
  createWorkspace,
  expect,
  mock,
  postToWfe,
  signIn,
  signInToNewWorkspace,
  test,
} from "./support/mock";

// The workspace picker, the account menu (which switches workspace) and
// the shell's navigation: Ask, the main page (Founder's, in this build),
// which New chat at the sidebar's top opens, and the Explorer (an
// ontology's page with its own panel) on the ontology last opened, and
// Ask's Ontology picker; and the labelled sidebar on a section without a
// panel, Ask's threads under its sections, and on a section with one
// (Ontologies, Connectors, Settings) the rail of section icons, with the
// panel as the section's own sidebar beside it, its Back to where the
// reader was before; and the sidebar's width.

const CONTRACTS = "ont_acme_contracts";
/** What Founder's page asks of a new chat on Customer contracts. */
const HELLO = "What do you want to know about Customer contracts?";
/** The sidebar's sections, in order: New chat sits above them. */
const SECTIONS = ["Ontologies", "Agents", "Dashboards", "Connectors"];

/** The sidebar's section links, by their names. */
const sectionNames = (nav: Locator) =>
  nav
    .getByRole("link")
    .evaluateAll((links) => links.map((l) => l.textContent?.trim()));

/** A second ontology of Acme's, Orders: the newest, so the list's first. */
async function addOrders(page: Page): Promise<string> {
  return (
    await postToWfe(page, "/v1/workspaces/ws_acme/foundry/ontologies", {
      name: "Orders",
      tenantId: "ten_acme_orders",
      clientToken: "e2e-orders",
    })
  ).ontology.id;
}

test("a new user creates their first workspace", async ({ page }) => {
  await signIn(page, "grace@example.com");
  await expect(
    page.getByRole("heading", { name: "Create your first workspace" }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Create workspace" }).click();
  const dialog = page.getByRole("dialog", { name: "Create a workspace" });
  await dialog.getByLabel("Workspace name").fill("Globex Corp");
  await expect(dialog).toContainText("globex-corp");
  await dialog.getByRole("button", { name: "Create workspace" }).click();
  // It opens on its onboarding: Get started, for its first ontology.
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Get started" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Account and workspace: Globex Corp" }),
  ).toBeVisible();
  // Created through the BFF, in the stamp's default region.
  expect((await mock.stats()).requests).toContain("POST /v1/workspaces 200");
});

test("shows the WFE's reason when a workspace cannot be created", async ({
  page,
}) => {
  await signIn(page);
  // A taken slug is retried once with a suffix; when that is refused too,
  // the dialog says why.
  const sent: string[] = [];
  await page.route("**/papi/v1/workspaces", (route) => {
    if (route.request().method() !== "POST") return route.continue();
    sent.push(route.request().postDataJSON().slug);
    return route.fulfill({
      status: 409,
      contentType: "application/json",
      body: JSON.stringify({
        code: 6,
        message: "workspace already exists",
        details: [],
      }),
    });
  });
  const dialog = await createWorkspace(page, "Acme");
  await expect(dialog.getByRole("alert")).toContainText("already exists");
  expect(sent).toEqual(["acme", expect.stringMatching(/^acme-[a-z0-9]{4}$/)]);
});

test("creates, switches and chooses workspaces", async ({ page }) => {
  await signIn(page);
  // Acme opens on its main page, Ask.
  const ask = page.getByRole("heading", { level: 1, name: HELLO });
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect(ask).toBeVisible();
  await createWorkspace(page, "Initech");
  // Without an ontology, Initech opens on its onboarding wizard.
  const wizard = page.getByRole("heading", { level: 1, name: "Get started" });
  await expect(wizard).toBeVisible();

  // The account menu, at the sidebar's foot, switches workspace: who you
  // are there, the workspaces with the open one checked, All workspaces and
  // Create workspace, then Settings and Sign out.
  await page
    .getByRole("button", { name: "Account and workspace: Initech" })
    .click();
  const menu = page.getByRole("menu", {
    name: "Account and workspace: Initech",
  });
  await expect(menu).toContainText("Owner · ada@example.com");
  await expect(
    menu.getByRole("menuitemradio", { name: "Initech" }),
  ).toHaveAttribute("aria-checked", "true");
  await expect(
    menu.getByRole("menuitemradio", { name: "Acme" }),
  ).toHaveAttribute("aria-checked", "false");
  await expect(menu.getByRole("menuitem")).toHaveText([
    "All workspaces",
    "Create workspace",
    "Settings",
    "Sign out",
  ]);
  await menu.getByRole("menuitemradio", { name: "Acme" }).click();
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect(ask).toBeVisible();

  // The choice is remembered per browser.
  await page.reload();
  await expect(ask).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Account and workspace: Acme" }),
  ).toBeVisible();

  await page
    .getByRole("button", { name: "Account and workspace: Acme" })
    .click();
  await page.getByRole("menuitem", { name: "All workspaces" }).click();
  await expect(
    page.getByRole("heading", { name: "Choose a workspace" }),
  ).toBeVisible();
  const list = page.getByRole("list", { name: "Workspaces" });
  await expect(list.getByRole("button")).toHaveCount(2);
  await list.getByRole("button", { name: /Initech/ }).click();
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(wizard).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Account and workspace: Initech" }),
  ).toBeVisible();

  // A workspace not read yet opens on its own home: Initech, left on screen
  // while Acme is read, doesn't take the new URL to its onboarding.
  await page.reload();
  await expect(wizard).toBeVisible();
  await page
    .getByRole("button", { name: "Account and workspace: Initech" })
    .click();
  await page
    .getByRole("menu", { name: "Account and workspace: Initech" })
    .getByRole("menuitemradio", { name: "Acme" })
    .click();
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect(ask).toBeVisible();
});

test("lands on a new page's heading, and Back on the page left", async ({
  page,
}) => {
  await signIn(page);
  const ask = page.getByRole("heading", { level: 1, name: HELLO });
  await expect(ask).toBeVisible();
  await page
    .getByRole("navigation", { name: "Main navigation" })
    .getByRole("link", { name: "Dashboards" })
    .click();
  await expect(page).toHaveURL(/\/dashboards$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Dashboards" }),
  ).toBeFocused();
  await page.goBack();
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect(ask).toBeFocused();
});

test("navigates the shell", async ({ page }) => {
  await signIn(page);
  const nav = page.getByRole("navigation", { name: "Main navigation" });
  // Ontologies opens one: the list's first, none opened yet.
  await nav.getByRole("link", { name: "Ontologies" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Customer contracts" }),
  ).toBeVisible();
  await expect(nav.getByRole("link", { name: "Ontologies" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  await nav.getByRole("link", { name: "Connectors" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "General" }),
  ).toBeVisible();

  // The command palette finds pages: ⌘K opens it, the sidebar has no
  // button for it.
  await expect(
    page.getByRole("button", { name: "Search", exact: true }),
  ).toHaveCount(0);
  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("onto");
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`/ontology/${CONTRACTS}$`));
  // And its actions: New connector opens the kinds to add, Create an
  // ontology its form.
  await page.keyboard.press("ControlOrMeta+k");
  await palette.getByRole("combobox").fill("add data");
  await palette.getByRole("option", { name: /New connector/ }).click();
  await expect(page).toHaveURL(/\/data\/new$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "New connector" }),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  await palette.getByRole("combobox").fill("create ontology");
  await palette.getByRole("option", { name: /Create an ontology/ }).click();
  await expect(page).toHaveURL(/\/ontology\/new$/);

  await page.goto("/nowhere");
  await expect(
    page.getByRole("heading", { name: "We couldn’t find that page" }),
  ).toBeVisible();
});

test("opens the Explorer and Ask on the ontology last opened", async ({
  page,
}) => {
  await signIn(page);
  // The main page, Ask, opens the list's first, none opened yet in this
  // browser, and remembers it.
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
  const orders = await addOrders(page);
  // The app read the ontologies as it opened, before Orders was made, and
  // keeps that list for a few seconds: read it again, with the one Ask
  // opened forgotten.
  await page.evaluate(() =>
    localStorage.removeItem("foundry.ontology.last.v1:ws_acme"),
  );
  await page.goto("/");
  const nav = page.getByRole("navigation", { name: "Main navigation" }),
    ontologies = nav.getByRole("link", { name: "Ontologies" }),
    newChat = page.getByRole("link", { name: "New chat" }),
    picker = page.getByRole("combobox", { name: "Ontology" });
  await expect.poll(() => sectionNames(nav)).toEqual(SECTIONS);
  // None opened yet: the list's first, now Orders.
  await expect(page).toHaveURL(new RegExp(`/ask/${orders}$`));

  // /explore opens the ontology Ask opened, with no picker of another: an
  // ontology's Explorer link opens its own. Its pages are Ontologies' in the
  // sidebar, beside the Explorer's own panel.
  await page.goto("/explore");
  await expect(page).toHaveURL(new RegExp(`/explore/${orders}$`));
  await expect(
    page.getByRole("heading", { level: 1, name: "Explorer" }),
  ).toBeVisible();
  await expect(picker).toHaveCount(0);
  await expect(ontologies).toHaveAttribute("aria-current", "page");
  await expect(nav.locator(".hf-subnav-link")).toHaveCount(0);
  await expect(
    page.getByRole("complementary", { name: "Ontologies" }),
  ).toHaveCount(0);
  await expect(page.locator(".hf-section-panel")).toHaveCount(1);

  // An ontology opened is the one they open next, Ontologies too.
  await ontologies.click();
  await expect(page).toHaveURL(new RegExp(`/ontology/${orders}$`));
  await page
    .getByRole("complementary", { name: "Ontologies" })
    .getByRole("link", { name: /^Customer contracts/ })
    .click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Customer contracts" }),
  ).toBeVisible();
  await newChat.click();
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}\\?new=1$`));
  // Nothing is loaded yet: Founder's page says the Analyst has nothing to
  // answer from, and still offers its composer.
  await expect(
    page.getByRole("heading", { level: 1, name: HELLO }),
  ).toBeVisible();
  await expect(page.getByRole("main")).toContainText(
    "Nothing is loaded yet, so Founder can’t answer questions about the data until it is; it can help you load it.",
  );
  await expect(
    page.getByRole("main").getByRole("form", { name: "Message Founder" }),
  ).toBeVisible();
  await expect(picker).toHaveText("Customer contracts");
  await expect(newChat).toHaveAttribute("aria-current", "page");
  await expect(nav.locator('[aria-current="page"]')).toHaveCount(0);
  await expect(ontologies).not.toHaveClass(/is-active/);
  await expect(nav.locator(".hf-subnav-link")).toHaveCount(0);
  await page.goto("/explore");
  await expect(page).toHaveURL(new RegExp(`/explore/${CONTRACTS}$`));

  // One that no longer exists gives way to the list's first. It is stored as
  // the next page loads: the Explorer above remembers its ontology once its
  // chunk is in, which can be after the URL changed and would overwrite it.
  await page.addInitScript(() =>
    localStorage.setItem("foundry.ontology.last.v1:ws_acme", "ont_gone"),
  );
  await page.goto("/ask");
  await expect(page).toHaveURL(new RegExp(`/ask/${orders}$`));
});

test("switches the ontology from Ask's header, and offers none in the Explorer's", async ({
  page,
}) => {
  await signIn(page);
  const orders = await addOrders(page);
  const picker = page.getByRole("combobox", { name: "Ontology" });
  // The graph, Records and an entity's page are the ontology's own: no
  // picker. Nothing is loaded yet, so each offers to load data.
  const loadData = page.getByRole("main").getByRole("link", {
    name: "Load data",
  });
  for (const path of [
    `/explore/${CONTRACTS}`,
    `/explore/${CONTRACTS}/records`,
    `/explore/${CONTRACTS}/entities/${Buffer.from("Customer\0k:cus_GLOBEX01").toString("base64url")}?tab=facts`,
  ]) {
    await page.goto(path);
    await expect(loadData).toBeVisible();
    await expect(picker).toHaveCount(0);
  }
  // Ask opens the other's new chat.
  await page.goto(`/ask/${CONTRACTS}?new=1`);
  await expect(picker).toHaveText("Customer contracts");
  await choose(picker, "Orders");
  await expect(page).toHaveURL(new RegExp(`/ask/${orders}$`));
  await expect(page.getByRole("link", { name: "New chat" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  // And back, as the picker says.
  await choose(picker, "Customer contracts");
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
});

test("offers a new workspace only its account menu until it has an ontology", async ({
  page,
}) => {
  await signInToNewWorkspace(page);
  const nav = page.getByRole("navigation", { name: "Main navigation" }),
    newChat = page.getByRole("link", { name: "New chat" }),
    palette = page.getByRole("dialog", { name: "Search your workspace" });
  // No New chat, no Settings link and one section, Get started, back to the
  // onboarding: the sidebar holds it, the workspace and the account.
  await expect(nav.getByRole("link")).toHaveText(["Get started"]);
  await expect(newChat).toHaveCount(0);
  await expect(
    page.getByRole("link", { name: "Settings", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Account and workspace: Globex" }),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  await expect(palette).toHaveCount(0);
  // The main page, the Explorer and Ask lead to the wizard.
  for (const path of ["/", "/explore", "/ask"]) {
    await page.goto(path);
    await expect(page).toHaveURL(/\/ontology\/new$/);
  }
  // The account menu's Settings is the way in, and Settings keeps its
  // panel, where the plan a database connection needs is.
  await page.getByRole("button", { name: "Account" }).click();
  await expect(page.getByRole("menu").getByRole("menuitem")).toHaveText([
    "All workspaces",
    "Create workspace",
    "Settings",
    "Sign out",
  ]);
  await page.getByRole("menuitem", { name: "Settings" }).click();
  await expect(page).toHaveURL(/\/settings$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "General" }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("navigation", { name: "Settings pages" })
      .getByRole("link", { name: "Plan", exact: true }),
  ).toBeVisible();

  // Its first ontology brings New chat, the sections, the palette and
  // Settings.
  await createFirstOntology(page);
  await expect(newChat).toBeVisible();
  await expect(nav.getByRole("link", { name: "Connectors" })).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Settings", exact: true }),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  await expect(palette).toBeVisible();
});

test("shows the labelled sidebar with Ask's threads, and the rail beside a section's own sidebar, whose Back returns", async ({
  page,
}) => {
  await signIn(page);
  const nav = page.getByRole("navigation", { name: "Main navigation" }),
    newChat = page.getByRole("link", { name: "New chat" }),
    threads = page.getByRole("region", { name: "Threads" }),
    newMenu = threads.getByRole("button", { name: "New…" }),
    panel = page.locator(".hf-section-panel"),
    rail = page.locator(".hf-sidebar.is-rail"),
    back = panel.getByRole("link", { name: /^Back/ }),
    title = panel.locator(".hf-side-title");
  // The main page is Ask, which New chat, above the sections, opens: it is
  // current there, each section a link with its name, and Ask's threads
  // under them, in the sidebar itself. Nothing collapses or hides it.
  const sections = SECTIONS;
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect.poll(() => sectionNames(nav)).toEqual(sections);
  await expect(newChat).toHaveAttribute("aria-current", "page");
  await expect(nav.locator('[aria-current="page"]')).toHaveCount(0);
  await expect(newMenu).toBeVisible();
  await expect(panel).toHaveCount(0);
  await expect(rail).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: /^(Hide|Show|Collapse|Expand) / }),
  ).toHaveCount(0);
  // The ontology is picked in the page's bar, beside the load.
  await expect(threads.getByRole("combobox")).toHaveCount(0);
  await expect(
    page.getByRole("main").getByRole("combobox", { name: "Ontology" }),
  ).toHaveText("Customer contracts");

  // The sidebar's controls take focus in order, top to bottom, the threads
  // after the sections.
  await page.getByRole("link", { name: "Helix Foundry home" }).focus();
  const expected = ["New chat", ...sections, "Resize Threads", "New…"];
  const order: string[] = [];
  for (let i = 0; i < expected.length; i++) {
    await page.keyboard.press("Tab");
    order.push(
      await page.evaluate(() => {
        const el = document.activeElement!;
        return (el.getAttribute("aria-label") || el.textContent || "").trim();
      }),
    );
  }
  expect(order).toEqual(expected);

  // A section with a panel collapses the sidebar to the rail, its links
  // icons named as the sections, and shows the panel beside it as the
  // section's own sidebar: the Connectors explorer, and the Ontologies
  // panel, each under its title and a Back to where the reader was. The
  // threads don't show beside a panel.
  const connectors = nav.getByRole("link", { name: "Connectors" });
  await connectors.click();
  await expect(
    page.getByRole("complementary", { name: "Connectors" }),
  ).toBeVisible();
  await expect(rail).toBeVisible();
  await expect.poll(() => sectionNames(nav)).toEqual(sections);
  // Named by their hidden names; a fine pointer's page preview shows the
  // name in place of a title (sidebar-preview.spec.ts).
  await expect(
    nav.getByRole("link", { name: "Dashboards", exact: true }),
  ).not.toHaveAttribute("title", /./);
  await expect(connectors).toHaveAttribute("aria-current", "page");
  await expect(nav.locator('[aria-current="page"]')).toHaveCount(1);
  await expect(newChat).not.toHaveAttribute("aria-current");
  await expect(threads).toHaveCount(0);
  await expect(title).toHaveText("Connectors");
  await expect(back).toHaveAccessibleName("Back to Founder");
  await expect(back).toHaveAttribute("href", `/ask/${CONTRACTS}`);
  // The rail and the section's sidebar sit side by side, as wide together
  // as the rail and the labelled sidebar, once they have moved there.
  await expect.poll(async () => (await rail.boundingBox())!.width).toBe(60);
  await expect.poll(async () => (await panel.boundingBox())!.width).toBe(288);
  const [railBox, panelBox] = await Promise.all([
    rail.boundingBox(),
    panel.boundingBox(),
  ]);
  expect(panelBox!.x).toBe(railBox!.x + railBox!.width);
  await nav.getByRole("link", { name: "Ontologies" }).click();
  await expect(
    page.getByRole("complementary", { name: "Ontologies" }),
  ).toBeVisible();
  await expect(panel).toHaveCount(1);
  await expect(title).toHaveText("Ontologies");
  await expect(panel.getByRole("link", { name: "New ontology" })).toBeVisible();
  // Back returns to Connectors, whose Back is to Founder again, never to
  // Ontologies.
  await expect(back).toHaveAccessibleName("Back to Connectors");
  await back.click();
  await expect(page).toHaveURL(/\/data$/);
  await expect(title).toHaveText("Connectors");
  await expect(back).toHaveAccessibleName("Back to Founder");
  await back.click();
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect(rail).toHaveCount(0);
  await expect(newMenu).toBeVisible();

  // The Explorer, opened from an ontology's pages, goes back to them.
  await page
    .getByRole("navigation", { name: "Main navigation" })
    .getByRole("link", { name: "Ontologies" })
    .click();
  await page
    .getByRole("complementary", { name: "Ontologies" })
    .getByRole("link", { name: "Explorer" })
    .click();
  await expect(page).toHaveURL(new RegExp(`/explore/${CONTRACTS}$`));
  await expect(title).toHaveText("Explorer");
  await expect(back).toHaveAccessibleName("Back to Ontologies");
  await back.click();
  await expect(page).toHaveURL(new RegExp(`/ontology/${CONTRACTS}$`));
  await expect(back).toHaveAccessibleName("Back to Founder");

  // Settings is a section with a panel too: its pages in their groups.
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "General" }),
  ).toBeVisible();
  await expect.poll(() => sectionNames(nav)).toEqual(sections);
  await expect(rail).toBeVisible();
  await expect(title).toHaveText("Settings");
  await expect(
    page
      .getByRole("complementary", { name: "Settings" })
      .getByRole("navigation", { name: "Settings pages" }),
  ).toBeVisible();
  await expect(back).toHaveAccessibleName("Back to Ontologies");
  await expect(threads).toHaveCount(0);
  await expect(
    page.getByRole("link", { name: "Settings", exact: true }),
  ).toHaveAttribute("aria-current", "page");

  // The sidebar's other controls: the account's menu, ⌘K's palette and
  // the mark, which opens the main page, Ask, with its threads.
  await page
    .getByRole("button", { name: "Account and workspace: Acme" })
    .click();
  await expect(
    page.getByRole("menuitem", { name: "All workspaces" }),
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await page.keyboard.press("ControlOrMeta+k");
  await expect(
    page.getByRole("dialog", { name: "Search your workspace" }),
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await page.getByRole("link", { name: "Helix Foundry home" }).click();
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect(newChat).toHaveAttribute("aria-current", "page");
  await expect(newMenu).toBeVisible();
});

test("keeps Connectors among the sections, under Ontologies, on a desk and in a phone's drawer", async ({
  page,
}) => {
  await signIn(page);
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  const nav = page.getByRole("navigation", { name: "Main navigation" }),
    connectors = nav.getByRole("link", { name: "Connectors" });
  // The sections' last, right under Ontologies; the foot has no nav of its
  // own.
  await expect.poll(() => sectionNames(nav)).toEqual(SECTIONS);
  await expect(page.getByRole("navigation", { name: "Data" })).toHaveCount(0);
  await expect(connectors).not.toHaveAttribute("aria-current");
  const [ontologies, link] = await Promise.all([
    nav.getByRole("link", { name: "Ontologies" }).boundingBox(),
    connectors.boundingBox(),
  ]);
  expect(link!.y).toBeGreaterThan(ontologies!.y);
  expect(link!.x).toBe(ontologies!.x);

  // Current on /data and its pages, with its explorer beside the sidebar.
  await connectors.click();
  await expect(page).toHaveURL(/\/data$/);
  await expect(connectors).toHaveAttribute("aria-current", "page");
  await expect(
    page.getByRole("complementary", { name: "Connectors" }),
  ).toBeVisible();
  await page.goto("/data/connections/conn_acme_stripe");
  await expect(connectors).toHaveAttribute("aria-current", "page");

  // On a phone, Ask's drawer holds the sidebar, Connectors among its
  // sections; it closes the drawer and opens the section.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/ask");
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}`));
  const drawer = page.getByRole("dialog", { name: "Navigation" }),
    sections = drawer.getByRole("navigation", { name: "Main navigation" });
  await page.getByRole("button", { name: "Open navigation" }).click();
  await expect(sections.getByRole("link")).toHaveCount(4);
  await sections.getByRole("link", { name: "Connectors" }).click();
  await expect(drawer).toHaveCount(0);
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
  // There the drawer is the rail beside the explorer, Connectors current.
  await page.getByRole("button", { name: "Open navigation" }).click();
  await expect(
    drawer
      .locator(".hf-sidebar-inner.is-rail")
      .getByRole("navigation", { name: "Main navigation" })
      .getByRole("link", { name: "Connectors" }),
  ).toHaveAttribute("aria-current", "page");
  await expect(
    drawer.getByRole("complementary", { name: "Connectors" }),
  ).toBeVisible();
});

/** One frame of the sidebar: its width, its section sidebar's, and where
 * each of its icons is, by its control's name (a toggle's with " (toggle)",
 * so Founder's dock is told from a link). */
type SidebarFrame = {
  sidebar: number;
  panel: number | null;
  icons: Record<string, { x: number; y: number }>;
};

/** Records the sidebar every frame from now on, into window.sidebarFrames. */
const recordSidebar = (page: Page) =>
  page.evaluate(() => {
    const frames: SidebarFrame[] = [];
    (window as unknown as { sidebarFrames: SidebarFrame[] }).sidebarFrames =
      frames;
    const start = performance.now();
    const tick = () => {
      const icons: SidebarFrame["icons"] = {};
      for (const icon of document.querySelectorAll(
        ".hf-sidebar :is(.hf-nav-link > svg, .hf-ws-mark, .hf-avatar)",
      )) {
        const control = icon.closest("a, button")!,
          box = icon.getBoundingClientRect(),
          name =
            control.getAttribute("aria-label") || control.textContent!.trim();
        icons[
          control.hasAttribute("aria-pressed") ? `${name} (toggle)` : name
        ] = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
      }
      const panel = document.querySelector(".hf-section-panel");
      frames.push({
        sidebar: document.querySelector(".hf-sidebar")!.getBoundingClientRect()
          .width,
        panel: panel && panel.getBoundingClientRect().width,
        icons,
      });
      if (performance.now() - start < 1200) requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  });
const recorded = async (page: Page) => {
  await page.waitForTimeout(1300);
  return page.evaluate(
    () =>
      (window as unknown as { sidebarFrames: SidebarFrame[] }).sidebarFrames,
  );
};

test("eases between the labelled sidebar and the rail, every icon staying put", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  // Whether the sidebar has moved since the page loaded.
  await page.addInitScript(() => {
    const w = window as unknown as { sidebarMoved: boolean };
    w.sidebarMoved = false;
    new MutationObserver(() => {
      if (
        document.querySelector(
          ".hf-shell.is-resizing, .hf-section-panel:is(.is-entering, .is-leaving)",
        )
      )
        w.sidebarMoved = true;
    }).observe(document, {
      subtree: true,
      childList: true,
      attributes: true,
      attributeFilter: ["class"],
    });
  });
  await signIn(page);
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  const panel = page.locator(".hf-section-panel"),
    connectors = page
      .getByRole("navigation", { name: "Main navigation" })
      .getByRole("link", { name: "Connectors" }),
    newChat = page.getByRole("link", { name: "New chat" }),
    moved = () =>
      page.evaluate(
        () => (window as unknown as { sidebarMoved: boolean }).sidebarMoved,
      );
  expect(await moved()).toBe(false);
  // Every icon of the sidebar's is on the rail's centre line.
  await recordSidebar(page);
  const still = (await recorded(page)).at(-1)!;
  const names = Object.keys(still.icons);
  expect(names).toEqual(
    expect.arrayContaining([
      "Helix Foundry home",
      "New chat",
      "Dashboards",
      "Agents",
      "Ontologies",
      "Connectors",
      "Feedback",
      "Settings",
      "Account and workspace: Acme",
    ]),
  );
  for (const name of names) expect(still.icons[name]!.x).toBeCloseTo(30, 0);

  // Into the rail: the width eases down while the section's sidebar comes
  // out beside it, and no icon moves, in any frame.
  const steady = (frames: SidebarFrame[], from: SidebarFrame) => {
    for (const frame of frames)
      for (const name of names) {
        const at = frame.icons[name]!;
        expect(Math.abs(at.x - from.icons[name]!.x), name).toBeLessThan(0.5);
        expect(Math.abs(at.y - from.icons[name]!.y), name).toBeLessThan(0.5);
      }
  };
  await recordSidebar(page);
  await connectors.click();
  let frames = await recorded(page);
  steady(frames, still);
  expect(frames.some((f) => f.sidebar > 60 && f.sidebar < 288)).toBe(true);
  expect(
    frames.some((f) => f.panel !== null && f.panel > 1 && f.panel < 288),
  ).toBe(true);
  expect(frames.at(-1)).toMatchObject({ sidebar: 60, panel: 288 });
  // Founder's dock, which Founder's page has none of, joins above the rows
  // without moving them.
  expect(frames.at(-1)!.icons["Founder side chat (toggle)"]!.x).toBeCloseTo(
    30,
    0,
  );

  // And out: the section's sidebar goes back under the rail as it widens.
  await recordSidebar(page);
  await newChat.click();
  frames = await recorded(page);
  steady(frames, still);
  expect(frames.some((f) => f.sidebar > 60 && f.sidebar < 288)).toBe(true);
  expect(frames.some((f) => f.panel !== null && f.panel < 288)).toBe(true);
  expect(frames.at(-1)).toMatchObject({ sidebar: 288, panel: null });
  await expect(panel).toHaveCount(0);

  // A page that opens in the rail starts there, without moving.
  await page.goto("/data");
  await expect(panel).toBeVisible();
  await expect(page.locator(".hf-sidebar.is-rail")).toBeVisible();
  expect(await moved()).toBe(false);

  // A reader who asks for less motion gets none.
  await page.emulateMedia({ reducedMotion: "reduce" });
  await recordSidebar(page);
  await newChat.click();
  await expect(panel).toHaveCount(0);
  frames = await recorded(page);
  expect(frames.every((f) => f.sidebar === 60 || f.sidebar === 288)).toBe(true);
  await connectors.click();
  await expect(panel).toHaveCount(1);
  expect(await moved()).toBe(false);
});

test("moves the line above Ask's threads by keys and by dragging, and remembers it", async ({
  page,
}) => {
  await signIn(page);
  // Sign-in lands on /ask, which then opens the ontology (a redirect). Once
  // that page has rendered, the shell moves focus to its heading, so the
  // handle is focused only after the shell has said the page's title.
  await expect(
    page.locator(".hf-sr-only[aria-live=polite][aria-atomic=true]"),
  ).toHaveText(HELLO);
  const handle = page.getByRole("separator", {
      name: "Resize Threads",
    }),
    // The blocks under the sections (the threads, and a section's own above
    // them) share one scrolling area, which keeps SECTION_MIN_HEIGHT.
    threads = page.locator(".hf-sidebar-section"),
    nav = page.getByRole("navigation", { name: "Main navigation" }),
    at = (value: number) =>
      expect(handle).toHaveAttribute("aria-valuenow", String(value)),
    bottomOf = async (l: Locator) => {
      const box = (await l.boundingBox())!;
      return box.y + box.height;
    };
  // It starts a little under the sections.
  await at(28);
  await expect(handle).toHaveAttribute("aria-orientation", "horizontal");
  await expect(handle).toHaveAttribute("aria-valuemin", "0");
  const max = Number(await handle.getAttribute("aria-valuemax"));
  expect(max).toBeGreaterThan(92);

  // The keys move it, no higher than the sections' links and no lower than
  // the threads keep their height above the sidebar's foot.
  await handle.focus();
  await page.keyboard.press("ArrowDown");
  await at(44);
  await page.keyboard.press("ArrowUp");
  await at(28);
  await page.keyboard.press("Shift+ArrowDown");
  await at(92);
  await page.keyboard.press("Home");
  await at(0);
  // The line itself, at the middle of its target, which straddles it.
  const line = (await handle.boundingBox())!;
  expect(line.y + line.height / 2).toBeGreaterThanOrEqual(await bottomOf(nav));
  await page.keyboard.press("ArrowUp");
  await at(0);
  await page.keyboard.press("End");
  await at(max);
  expect((await threads.boundingBox())!.height).toBeGreaterThanOrEqual(159);
  await expect(page.getByRole("button", { name: "Account" })).toBeInViewport();
  await page.keyboard.press("ArrowDown");
  await at(max);
  await page.keyboard.press("Home");

  // The pointer drags it, and past the end it comes back with the pointer.
  const box = (await handle.boundingBox())!,
    x = box.x + box.width / 2,
    y = box.y + box.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x, y + 5000, { steps: 2 });
  await at(max);
  await page.mouse.move(x, y + 60, { steps: 2 });
  await at(60);
  await page.mouse.up();
  await page.mouse.move(x, y + 90);
  await at(60);

  // This browser remembers it, on a phone's drawer too, where a finger moves
  // it.
  await page.reload();
  await at(60);
  const size = page.viewportSize()!;
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole("button", { name: "Open navigation" }).click();
  const drawer = page.getByRole("dialog", { name: "Navigation" }),
    inDrawer = drawer.getByRole("separator", {
      name: "Resize Threads",
    });
  await expect(inDrawer).toHaveAttribute("aria-valuenow", "60");
  await expect(inDrawer).toHaveCSS("touch-action", "none");
  await drawer.getByRole("button", { name: "Close navigation" }).click();
  // Its exit has played: the leaving copy holds a sidebar of its own.
  await expect(page.locator("dialog[data-closing]")).toHaveCount(0);

  // A short window gives the threads their height first, and a taller one
  // has the choice back.
  await page.setViewportSize({ width: size.width, height: 420 });
  await at(0);
  await expect(handle).toHaveAttribute("aria-valuemax", "0");
  expect((await threads.boundingBox())!.height).toBeGreaterThanOrEqual(160);
  await page.setViewportSize(size);
  await at(60);

  // A double-click puts it back, and a stored value that makes no sense
  // reads as the default.
  await handle.dblclick();
  await at(28);
  await page.evaluate(() =>
    localStorage.setItem("foundry.sidebar.sectionOffset", "soon"),
  );
  await page.reload();
  await at(28);
});

test("drags and keys the sidebar's width, keeps it per browser, and gives a section's sidebar the same", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await signIn(page);
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  const handle = page.getByRole("separator", { name: "Resize sidebar" }),
    sidebar = page.locator(".hf-sidebar"),
    at = (value: number) =>
      expect(handle).toHaveAttribute("aria-valuenow", String(value)),
    width = async () => Math.round((await sidebar.boundingBox())!.width);
  // It starts at 288px, between 240 and 400.
  await at(288);
  await expect(handle).toHaveAttribute("aria-orientation", "vertical");
  await expect(handle).toHaveAttribute("aria-valuemin", "240");
  await expect(handle).toHaveAttribute("aria-valuemax", "400");
  expect(await width()).toBe(288);

  // The keys move it, no further than its bounds.
  await handle.focus();
  await page.keyboard.press("ArrowRight");
  await at(304);
  await page.keyboard.press("ArrowLeft");
  await at(288);
  await page.keyboard.press("Shift+ArrowRight");
  await at(352);
  await page.keyboard.press("End");
  await at(400);
  await page.keyboard.press("ArrowRight");
  await at(400);
  await page.keyboard.press("Home");
  await at(240);
  await page.keyboard.press("Shift+ArrowLeft");
  await at(240);
  expect(await width()).toBe(240);

  // The pointer drags its edge, and past a bound it stays at it.
  const box = (await handle.boundingBox())!,
    x = box.x + box.width / 2,
    y = box.y + box.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x - 500, y, { steps: 2 });
  await at(240);
  await page.mouse.move(x + 80, y, { steps: 2 });
  await at(320);
  await page.mouse.up();
  await page.mouse.move(x + 120, y);
  await at(320);
  expect(await width()).toBe(320);

  // This browser keeps it, and a section's own sidebar is as wide, its
  // edge the same handle.
  await page.reload();
  await at(320);
  await page
    .getByRole("navigation", { name: "Main navigation" })
    .getByRole("link", { name: "Ontologies" })
    .click();
  const panel = page.getByRole("complementary", { name: "Ontologies" });
  await expect(panel).toBeVisible();
  await expect
    .poll(async () => Math.round((await panel.boundingBox())!.width))
    .toBe(320);
  await at(320);
  await handle.focus();
  await page.keyboard.press("ArrowLeft");
  await at(304);
  expect(Math.round((await panel.boundingBox())!.width)).toBe(304);

  // A double-click puts it back, and a stored value that makes no sense
  // reads as the default.
  await handle.dblclick();
  await at(288);
  await page.evaluate(() =>
    localStorage.setItem("foundry.sidebar.width", "wide"),
  );
  await page.reload();
  await at(288);
  // A phone has no handle: the drawer holds the sidebar.
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(handle).toBeHidden();
});

test("drags and keys Founder's dock column, keeps it, and widens the sidebar only as far as leaves the dock its room", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await signIn(page);
  await page.goto("/dashboards");
  await page
    .getByRole("button", { name: "Founder side chat", exact: true })
    .click();
  const column = page.locator(".hf-assistant"),
    edge = page
      .getByRole("complementary", { name: "Founder" })
      .getByRole("separator", { name: "Resize Founder" }),
    sidebar = page.getByRole("separator", { name: "Resize sidebar" }),
    at = (handle: Locator, value: number) =>
      expect(handle).toHaveAttribute("aria-valuenow", String(value)),
    width = async () => Math.round((await column.boundingBox())!.width);
  // Opened, its composer takes the focus once it loads.
  await expect(
    page
      .getByRole("complementary", { name: "Founder" })
      .getByRole("textbox", { name: "Message" }),
  ).toBeFocused();
  // It starts at 400px, a column.
  await at(edge, 400);
  await expect(edge).toHaveAttribute("aria-valuetext", "Founder 400 pixels");
  expect(await width()).toBe(400);

  // Its left edge widens it leftward; End stops where the page keeps its
  // least width beside it (1280 - 288 - 464 - 1), so it stays a column.
  await edge.focus();
  await page.keyboard.press("ArrowLeft");
  await at(edge, 416);
  await page.keyboard.press("ArrowRight");
  await at(edge, 400);
  await page.keyboard.press("Home");
  await at(edge, 360);
  await page.keyboard.press("End");
  await at(edge, 527);
  expect(await width()).toBe(527);
  await expect(column).toBeVisible();
  // The root holds its width, which the toasts outside the shell sit by.
  expect(
    await page.evaluate(() =>
      document.documentElement.style.getPropertyValue("--hf-dock-width"),
    ),
  ).toBe("527px");

  // Beside it the sidebar widens only as far as leaves it its room.
  await sidebar.focus();
  await page.keyboard.press("Home");
  await at(sidebar, 240);
  await page.keyboard.press("End");
  await at(sidebar, 288);
  await page.keyboard.press("ArrowRight");
  await at(sidebar, 288);
  await expect(column).toBeVisible();

  // The drawer's threshold moves with it: at 1200px a 527px dock is a
  // drawer, a 400px one a column.
  await page.setViewportSize({ width: 1200, height: 900 });
  await expect(column).toHaveCount(0);
  await page.setViewportSize({ width: 1280, height: 900 });
  await expect(column).toBeVisible();
  await edge.dblclick();
  await at(edge, 400);
  await page.setViewportSize({ width: 1200, height: 900 });
  await expect(column).toBeVisible();
  await page.setViewportSize({ width: 1280, height: 900 });

  // A drag follows the pointer; Escape puts it back, even before letting go.
  const box = (await edge.boundingBox())!,
    x = box.x + box.width / 2,
    y = box.y + box.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x - 60, y, { steps: 2 });
  await at(edge, 460);
  await page.keyboard.press("Escape");
  await at(edge, 400);
  await page.mouse.up();
  await at(edge, 400);
  expect(await width()).toBe(400);
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x - 40, y, { steps: 2 });
  await page.mouse.up();
  await at(edge, 440);

  // This browser keeps it.
  await page.reload();
  await at(edge, 440);
  expect(await width()).toBe(440);
});

test("a page's heading takes the focus after a navigation, with no ring", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/settings/members");
  // From the keyboard, which is when a ring would show.
  const link = page
    .getByRole("complementary", { name: "Settings" })
    .getByRole("link", { name: "Appearance" });
  await link.focus();
  await page.keyboard.press("Enter");
  const heading = page.getByRole("heading", { level: 1, name: "Appearance" });
  await expect(heading).toBeFocused();
  expect(await heading.evaluate((h) => getComputedStyle(h).outlineStyle)).toBe(
    "none",
  );
  // The skip link focuses it the same way.
  await page.goto("/settings/members");
  const members = page.getByRole("heading", { level: 1, name: "Members" });
  await expect(members).toBeVisible();
  await page.locator(".hf-skip").focus();
  await page.keyboard.press("Enter");
  await expect(members).toBeFocused();
  expect(await members.evaluate((h) => getComputedStyle(h).outlineStyle)).toBe(
    "none",
  );
});
