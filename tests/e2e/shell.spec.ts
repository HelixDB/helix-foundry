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

// The workspace picker, the switcher and the shell's navigation: Ask, the
// main page (Founder's, in this build), and the Explorer (an ontology's page
// with its own panel) on the ontology last opened, and Ask's Ontology
// picker; and the labelled sidebar on a section without a panel, Ask's
// threads under its sections, and on a section with one the rail of section
// icons, with the panel as the section's own sidebar beside it, its Back to
// where the reader was before; and the sidebar's width.

const CONTRACTS = "ont_acme_contracts";
/** What Founder's page asks of a new chat on Customer contracts. */
const HELLO = "What do you want to know about Customer contracts?";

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
    page.getByRole("button", { name: "Workspace: Globex Corp" }),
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

  await page.getByRole("button", { name: "Workspace: Initech" }).click();
  await page.getByRole("menuitemradio", { name: "Acme" }).click();
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect(ask).toBeVisible();

  // The choice is remembered per browser.
  await page.reload();
  await expect(ask).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Workspace: Acme" }),
  ).toBeVisible();

  await page.getByRole("button", { name: "Workspace: Acme" }).click();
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
    page.getByRole("button", { name: "Workspace: Initech" }),
  ).toBeVisible();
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
  await page
    .getByRole("navigation", { name: "Data" })
    .getByRole("link", { name: "Connectors" })
    .click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
  await page.getByRole("link", { name: "Settings" }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Settings" }),
  ).toBeVisible();

  // The command palette finds pages.
  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("onto");
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`/ontology/${CONTRACTS}$`));
  // And its actions: Add data opens the source picker, Create an ontology
  // its form.
  const search = page.getByRole("button", { name: "Search", exact: true });
  await search.click();
  await palette.getByRole("combobox").fill("add data");
  await palette.getByRole("option", { name: /Add data/ }).click();
  await expect(page).toHaveURL(/\/data\?add=1$/);
  await expect(page.locator("dialog[open]")).toHaveAttribute(
    "aria-label",
    "Where is your data?",
  );
  await page.keyboard.press("Escape");
  await search.click();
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
    picker = page.getByRole("combobox", { name: "Ontology" });
  await expect
    .poll(() => sectionNames(nav))
    .toEqual(["Founder", "Dashboards", "Workflows", "Ontologies"]);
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
  await nav.getByRole("link", { name: "Founder", exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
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
  await expect(
    nav.getByRole("link", { name: "Founder", exact: true }),
  ).toHaveAttribute("aria-current", "page");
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

test("offers a new workspace only its switcher and account until it has an ontology", async ({
  page,
}) => {
  await signInToNewWorkspace(page);
  const nav = page.getByRole("navigation", { name: "Main navigation" }),
    search = page.getByRole("button", { name: "Search", exact: true }),
    palette = page.getByRole("dialog", { name: "Search your workspace" });
  // No search, no Settings link and one section, Get started, back to the
  // onboarding: the sidebar holds it, the workspace and the account.
  await expect(nav.getByRole("link")).toHaveText(["Get started"]);
  await expect(page.getByRole("navigation", { name: "Data" })).toHaveCount(0);
  await expect(search).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Settings" })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Workspace: Globex" }),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  await expect(palette).toHaveCount(0);
  // The main page, the Explorer and Ask lead to the wizard.
  for (const path of ["/", "/explore", "/ask"]) {
    await page.goto(path);
    await expect(page).toHaveURL(/\/ontology\/new$/);
  }
  // The account menu offers the plan, not Settings or Members.
  await page.getByRole("button", { name: "Account" }).click();
  await expect(
    page.getByRole("menuitem", { name: /Plan & billing/ }),
  ).toBeVisible();
  for (const name of ["Settings", "Members"])
    await expect(page.getByRole("menuitem", { name, exact: true })).toHaveCount(
      0,
    );
  await page.keyboard.press("Escape");

  // Its first ontology brings the sections, search and Settings.
  await createFirstOntology(page);
  await expect(
    page
      .getByRole("navigation", { name: "Data" })
      .getByRole("link", { name: "Connectors" }),
  ).toBeVisible();
  await expect(page.getByRole("link", { name: "Settings" })).toBeVisible();
  await search.click();
  await expect(palette).toBeVisible();
});

test("shows the labelled sidebar with Ask's threads, and the rail beside a section's own sidebar, whose Back returns", async ({
  page,
}) => {
  await signIn(page);
  const nav = page.getByRole("navigation", { name: "Main navigation" }),
    threads = page.getByRole("region", { name: "Threads" }),
    panel = page.locator(".hf-section-panel"),
    rail = page.locator(".hf-sidebar.is-rail"),
    back = panel.getByRole("link", { name: /^Back/ }),
    title = panel.locator(".hf-side-title");
  // The main page is Ask, the sidebar's first section: each section a link
  // with its name, the open one current, and Ask's threads under them, in
  // the sidebar itself. Nothing collapses or hides it.
  const sections = ["Founder", "Dashboards", "Workflows", "Ontologies"];
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect.poll(() => sectionNames(nav)).toEqual(sections);
  await expect(nav.locator('[aria-current="page"]')).toHaveText("Founder");
  await expect(threads.getByRole("link", { name: "New chat" })).toBeVisible();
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

  // The sidebar's controls take focus in order, the threads after the
  // sections.
  await page.getByRole("link", { name: "Helix Foundry home" }).focus();
  const expected = [
    "Search",
    "Workspace: Acme",
    ...sections,
    "Resize Threads",
    "New chat",
  ];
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
  // threads stay Ask's.
  const connectors = page
    .getByRole("navigation", { name: "Data" })
    .getByRole("link", { name: "Connectors" });
  await connectors.click();
  await expect(
    page.getByRole("complementary", { name: "Connectors explorer" }),
  ).toBeVisible();
  await expect(rail).toBeVisible();
  await expect.poll(() => sectionNames(nav)).toEqual(sections);
  await expect(nav.getByRole("link", { name: "Dashboards" })).toHaveAttribute(
    "title",
    "Dashboards",
  );
  await expect(connectors).toHaveAttribute("aria-current", "page");
  await expect(nav.locator('[aria-current="page"]')).toHaveCount(0);
  await expect(threads).toHaveCount(0);
  await expect(title).toHaveText("Connectors");
  await expect(back).toHaveAccessibleName("Back to Founder");
  await expect(back).toHaveAttribute("href", `/ask/${CONTRACTS}`);
  // The rail and the section's sidebar sit side by side, as wide together
  // as the rail and the labelled sidebar.
  const [railBox, panelBox] = await Promise.all([
    rail.boundingBox(),
    panel.boundingBox(),
  ]);
  expect(railBox!.width).toBe(60);
  expect(panelBox!.x).toBe(railBox!.x + railBox!.width);
  expect(panelBox!.width).toBe(288);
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
  await expect(threads.getByRole("link", { name: "New chat" })).toBeVisible();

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

  // Settings has the labelled sidebar too, without a panel.
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await expect(
    page.getByRole("heading", { level: 1, name: "Settings" }),
  ).toBeVisible();
  await expect.poll(() => sectionNames(nav)).toEqual(sections);
  await expect(panel).toHaveCount(0);
  await expect(rail).toHaveCount(0);
  await expect(threads).toHaveCount(0);
  await expect(
    page.getByRole("link", { name: "Settings", exact: true }),
  ).toHaveAttribute("aria-current", "page");

  // The sidebar's other controls: the workspace's menu, search and the
  // mark, which opens the main page, Ask, with its threads.
  await page.getByRole("button", { name: "Workspace: Acme" }).click();
  await expect(
    page.getByRole("menuitem", { name: "All workspaces" }),
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await page.getByRole("button", { name: "Search", exact: true }).click();
  await expect(
    page.getByRole("dialog", { name: "Search your workspace" }),
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await page.getByRole("link", { name: "Helix Foundry home" }).click();
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  await expect(nav.locator('[aria-current="page"]')).toHaveText("Founder");
  await expect(threads.getByRole("link", { name: "New chat" })).toBeVisible();
});

test("keeps Connectors at the sidebar's foot, above Feedback, on a desk and in a phone's drawer", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await signIn(page);
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}$`));
  const nav = page.getByRole("navigation", { name: "Main navigation" }),
    foot = page.getByRole("navigation", { name: "Data" }),
    connectors = foot.getByRole("link", { name: "Connectors" }),
    feedback = page.getByRole("button", { name: "Feedback", exact: true });
  // Not among the sections: right above Feedback, as tall as it.
  await expect(nav.getByRole("link", { name: "Connectors" })).toHaveCount(0);
  await expect(foot.getByRole("link")).toHaveText(["Connectors"]);
  await expect(connectors).not.toHaveAttribute("aria-current");
  const [link, button, sections] = await Promise.all([
    connectors.boundingBox(),
    feedback.boundingBox(),
    nav.boundingBox(),
  ]);
  expect(link!.y).toBeGreaterThan(sections!.y + sections!.height);
  expect(button!.y - (link!.y + link!.height)).toBeGreaterThanOrEqual(0);
  expect(button!.y - (link!.y + link!.height)).toBeLessThan(4);
  // Sub-pixel layout can differ in the last float bits between the two.
  expect(link!.height).toBeCloseTo(button!.height, 1);
  expect(link!.x).toBe(button!.x);
  // The keys reach it where it shows: Feedback, then the account, next.
  await connectors.focus();
  await page.keyboard.press("Tab");
  await expect(feedback).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(connectors).toBeFocused();

  // Its section is unchanged: current on /data, with its explorer beside the
  // sidebar.
  await connectors.click();
  await expect(page).toHaveURL(/\/data$/);
  await expect(connectors).toHaveAttribute("aria-current", "page");
  await expect(nav.locator('[aria-current="page"]')).toHaveCount(0);
  await expect(
    page.getByRole("complementary", { name: "Connectors explorer" }),
  ).toBeVisible();
  await page.goto("/data/connections/conn_acme_stripe");
  await expect(connectors).toHaveAttribute("aria-current", "page");

  // On a phone, Ask's drawer holds the sidebar, Connectors at its foot; it
  // closes the drawer and opens the section.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/ask");
  await expect(page).toHaveURL(new RegExp(`/ask/${CONTRACTS}`));
  const drawer = page.getByRole("dialog", { name: "Navigation" });
  await page.getByRole("button", { name: "Open navigation" }).click();
  await expect(
    drawer
      .getByRole("navigation", { name: "Main navigation" })
      .getByRole("link"),
  ).toHaveCount(4);
  await drawer
    .getByRole("navigation", { name: "Data" })
    .getByRole("link", { name: "Connectors" })
    .click();
  await expect(drawer).toHaveCount(0);
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
  // There the drawer is the rail beside the explorer: Connectors current in
  // the rail's foot, right above Feedback.
  await page.getByRole("button", { name: "Open navigation" }).click();
  const rail = drawer.locator(".hf-rail"),
    railLink = rail
      .getByRole("navigation", { name: "Data" })
      .getByRole("link", { name: "Connectors" });
  await expect(railLink).toHaveAttribute("aria-current", "page");
  await expect(
    rail
      .getByRole("navigation", { name: "Main navigation" })
      .getByRole("link", { name: "Connectors" }),
  ).toHaveCount(0);
  await expect(
    drawer.getByRole("complementary", { name: "Connectors explorer" }),
  ).toBeVisible();
  const [icon, send] = await Promise.all([
    railLink.boundingBox(),
    rail.getByRole("button", { name: "Send feedback" }).boundingBox(),
  ]);
  expect(send!.y).toBeGreaterThan(icon!.y + icon!.height - 1);
  expect(send!.y - (icon!.y + icon!.height)).toBeLessThan(10);
  expect(icon!.height).toBeCloseTo(send!.height, 1);
});

test("moves the line above Ask's threads by keys and by dragging, and remembers it", async ({
  page,
}) => {
  await signIn(page);
  const handle = page.getByRole("separator", {
      name: "Resize Threads",
    }),
    threads = page.getByRole("region", { name: "Threads" }),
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
  expect((await handle.boundingBox())!.y).toBeGreaterThanOrEqual(
    await bottomOf(nav),
  );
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
  expect(Math.round((await panel.boundingBox())!.width)).toBe(320);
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
