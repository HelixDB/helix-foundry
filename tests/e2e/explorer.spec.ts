import type { Page } from "@playwright/test";
import {
  expect,
  loadContracts,
  mock,
  readName,
  signIn,
  test,
} from "./support/mock";

// The Explorer's layout, opened from an ontology's Explorer link: a slim bar
// over the view; the graph's labels and Records' types in its own panel
// beside the sidebar (the ontology and
// load meanwhile, and on an entity's page); the graph's overview and
// inspector as a right-hand sidebar the bar hides and shows; and, on a
// phone, the labels in the navigation drawer and the inspector a sheet.

const X = "/explore/ont_acme_contracts";

const graph = (page: Page) =>
  page.getByRole("application", { name: /^Graph of contracts: \d+ nodes/ });

test("puts the labels beside the sidebar and the overview down the right", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await page.goto(X);
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });

  // It fits the window.
  const view = (await page.locator(".ex-view.is-graph").boundingBox())!;
  expect(view.y + view.height).toBeLessThanOrEqual(900);

  // The slim bar: the view, the load (no ontology: its Explorer link chose
  // it) and the explorer's tools.
  await expect(
    page.getByRole("heading", { level: 1, name: "Explorer" }),
  ).toBeAttached();
  await expect(page.getByRole("radiogroup", { name: "View" })).toBeVisible();
  await expect(
    page.getByRole("combobox", { name: "Load", exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("combobox", { name: "Ontology" })).toHaveCount(0);
  await expect(
    page.getByRole("combobox", { name: "Jump to a node" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Reload from the database" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Keyboard shortcuts" }),
  ).toBeVisible();

  // The labels are the Explorer's panel, its own sidebar beside the rail,
  // where Ontologies is current, under the Explorer's title.
  const nav = page.getByRole("navigation", { name: "Main navigation" });
  await expect(page.locator(".hf-sidebar.is-rail")).toBeVisible();
  await expect(nav.getByRole("link")).toHaveCount(4);
  await expect(nav.getByRole("link", { name: "Ontologies" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  const labels = page.getByRole("complementary", { name: "Labels" });
  await expect(labels).toContainText("Customer");
  await expect(labels).toContainText("billed_to");
  await expect(
    labels.getByRole("checkbox", { name: "Show Foundry internals" }),
  ).toBeVisible();
  await expect(labels.locator(".hf-side-title")).toHaveText("Explorer");
  const sidebar = (await page.locator(".hf-sidebar").boundingBox())!;
  expect(Math.round((await labels.boundingBox())!.x)).toBe(
    Math.round(sidebar.x + sidebar.width),
  );

  // The overview runs down the right edge, under the bar.
  const inspector = page.getByRole("complementary", { name: "Inspector" });
  await expect(inspector).toContainText("Overview");
  await expect(inspector).toContainText("Read only");
  const side = (await inspector.boundingBox())!;
  expect(Math.round(side.x + side.width)).toBe(1440);
  expect(Math.round(side.y + side.height)).toBe(900);
  // A label picked beside the sidebar shows there.
  await labels.getByRole("button", { name: /^Customer node label/ }).click();
  await expect(inspector).toContainText("Node label");

  // The bar hides the overview, and that is remembered.
  await page.getByRole("button", { name: "Hide inspector" }).click();
  await expect(inspector).toHaveCount(0);
  await page.reload();
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
  const show = page.getByRole("button", { name: "Show inspector" });
  await expect(show).toHaveAttribute("aria-expanded", "false");
  await show.click();
  await expect(inspector).toBeVisible();

  // [ hides the labels' panel for the visit, and shows it again.
  await page.keyboard.press("[");
  await expect(labels).toHaveCount(0);
  await page.keyboard.press("[");
  await expect(labels).toContainText("Customer");

  // Every read went through query-read for this database; nothing wrote.
  const reads = (await mock.stats()).requests.filter((r) =>
    r.includes("/v1/databases:"),
  );
  expect(reads.length).toBeGreaterThan(0);
  expect(new Set(reads)).toEqual(
    new Set(["POST /v1/databases:query-read 200"]),
  );
});

test("keeps its bar to one row, what the canvas holds cut short first", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  const bar = page.locator(".ex-top"),
    stats = bar.locator(".ex-bar-stats");
  for (const width of [1440, 1200, 1120, 1024, 860]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(X);
    // The tools arrive with the version, and the counts with the first view:
    // neither moves what is under the bar.
    await expect(bar).toBeVisible();
    const height = Math.round((await bar.boundingBox())!.height);
    await expect(graph(page)).toBeVisible({ timeout: 15_000 });
    await expect(
      bar.getByRole("button", { name: "Reload from the database" }),
    ).toBeInViewport({ ratio: 1 });
    expect(Math.round((await bar.boundingBox())!.height)).toBe(height);
    expect(
      (await bar
        .getByRole("combobox", { name: "Jump to a node" })
        .boundingBox())!.width,
    ).toBeGreaterThan(80);
    // Nothing of the bar runs past its edge.
    expect(
      await bar.evaluate((el) => el.scrollWidth - el.clientWidth),
    ).toBeLessThanOrEqual(0);
    if (width > 1100)
      await expect(stats).toHaveAttribute("title", /nodes · .* edges$/);
  }
});

test("puts Records' types beside the sidebar, and the load meanwhile", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await page.goto(`${X}/records`);
  const types = page
    .getByRole("complementary", { name: "Types" })
    .getByRole("list", { name: "Types" });
  await expect(types.getByRole("button")).toHaveText([
    /^Contract/,
    "Customer64",
    "Invoice65",
  ]);
  await types.getByRole("button", { name: /^Invoice/ }).click();
  await expect(page).toHaveURL(/type=Invoice/);

  // Where the panel isn't on screen (narrow, it is in the drawer), they sit
  // above the table.
  await page.setViewportSize({ width: 700, height: 900 });
  const inline = page.getByRole("main").getByRole("list", { name: "Types" });
  await expect(inline.getByRole("button")).toHaveCount(3);
  await inline.getByRole("button", { name: /^Customer/ }).click();
  await expect(page).toHaveURL(/type=Customer/);
  await page.setViewportSize({ width: 1440, height: 900 });
  await expect(inline).toHaveCount(0);

  // An entity's page has nothing for the panel: it names the ontology and
  // the load, and opens the views.
  await page.goto(
    `${X}/entities/${Buffer.from("Customer\0k:cus_GLOBEX01").toString("base64url")}`,
  );
  await expect(
    page.getByRole("heading", { level: 1, name: "Globex Corporation" }),
  ).toBeVisible({ timeout: 15_000 });
  const context = page.getByRole("complementary", { name: "Explorer panel" });
  await expect(context).toContainText("Customer contracts");
  await expect(context).toContainText("contracts");
  await expect(context.getByRole("region", { name: "Load" })).toContainText(
    "Current · v3",
  );
  await context.getByRole("link", { name: "Records" }).click();
  await expect(page).toHaveURL(new RegExp(`${X}/records$`));
  await expect(
    page.getByRole("complementary", { name: "Types" }),
  ).toBeVisible();
});

test("opens from the ontology's Explorer link, its labels beside the sidebar", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await page.goto("/ontology/ont_acme_contracts");
  await page
    .getByRole("complementary", { name: "Ontologies" })
    .getByRole("list", { name: "Pages" })
    .getByRole("link", { name: "Explorer" })
    .click();
  await expect(page).toHaveURL(new RegExp(`${X}$`));
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
  // The Explorer's own panel takes the Ontologies panel's place; the
  // sidebar keeps Ontologies current, and no section named Explorer.
  await expect(
    page.getByRole("complementary", { name: "Labels" }),
  ).toContainText("Customer");
  await expect(
    page.getByRole("complementary", { name: "Ontologies" }),
  ).toHaveCount(0);
  const nav = page.getByRole("navigation", { name: "Main navigation" });
  await expect(nav.getByRole("link", { name: "Ontologies" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  await expect(nav.getByRole("link", { name: "Explorer" })).toHaveCount(0);
  // The sidebar's Ontologies goes back to the ontology.
  await nav.getByRole("link", { name: "Ontologies" }).click();
  await expect(page).toHaveURL(/\/ontology\/ont_acme_contracts$/);
});

test("on a phone, keeps the labels in the drawer and the inspector in a sheet", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await signIn(page);
  await loadContracts(page);
  await page.goto(X);
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("complementary", { name: "Labels" })).toHaveCount(
    0,
  );
  const tabs = page.getByRole("navigation", { name: "Explorer panels" });
  await tabs.getByRole("button", { name: "Labels" }).click();
  const drawer = page.getByRole("dialog", { name: "Navigation" });
  const labels = drawer.getByRole("complementary", { name: "Labels" });
  await expect(labels).toContainText("Customer");
  // Picking a label closes the drawer and shows it in the inspector.
  await labels.getByRole("button", { name: /^Customer node label/ }).click();
  await expect(drawer).toHaveCount(0);
  await expect(
    page.getByRole("complementary", { name: "Inspector" }),
  ).toContainText("Node label");
});

test("widens the inspector by its edge only as far as leaves the canvas its least width", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await signIn(page);
  await loadContracts(page);
  // The widest sidebar leaves the body 820px: the inspector may take 460.
  await page.evaluate(() =>
    localStorage.setItem("foundry.sidebar.width", "400"),
  );
  await page.goto(X);
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
  const inspector = page.getByRole("complementary", { name: "Inspector" }),
    edge = inspector.getByRole("separator", { name: "Resize inspector" }),
    canvas = async () => (await page.locator(".ex-main").boundingBox())!.width,
    now = async () => Number(await edge.getAttribute("aria-valuenow"));
  await expect(edge).toHaveAttribute("aria-valuenow", "360");
  await expect(edge).toHaveAttribute(
    "aria-controls",
    (await inspector.getAttribute("id"))!,
  );

  // Dragged far toward the canvas, it stops where the canvas keeps 360px,
  // short of its own 520.
  const box = (await edge.boundingBox())!,
    x = box.x + box.width / 2,
    y = box.y + box.height / 2;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x - 900, y, { steps: 3 });
  await page.mouse.up();
  await expect.poll(now).toBeGreaterThan(360);
  const widest = await now();
  expect(widest).toBeLessThan(520);
  expect(await canvas()).toBeGreaterThanOrEqual(359);
  // End stops there too, and the canvas is never covered.
  await edge.focus();
  await page.keyboard.press("Home");
  await expect(edge).toHaveAttribute("aria-valuenow", "300");
  await page.keyboard.press("End");
  await expect(edge).toHaveAttribute("aria-valuenow", String(widest));
  await expect(inspector).not.toHaveClass(/is-over/);
  expect(await canvas()).toBeGreaterThanOrEqual(359);

  // Escape puts a drag back; a double-click takes it to its default.
  const moved = (await edge.boundingBox())!;
  await page.mouse.move(moved.x + moved.width / 2, y);
  await page.mouse.down();
  await page.mouse.move(moved.x + moved.width / 2 + 60, y, { steps: 2 });
  await expect(edge).toHaveAttribute("aria-valuenow", String(widest - 60));
  await page.keyboard.press("Escape");
  await page.mouse.up();
  await expect(edge).toHaveAttribute("aria-valuenow", String(widest));
  await edge.dblclick();
  await expect(edge).toHaveAttribute("aria-valuenow", "360");
});

test("draws its first dots with its first two reads, then the links", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  const sent: string[] = [];
  await page.route("**/databases:query-read", async (route) => {
    sent.push(readName(route.request()));
    await route.continue();
  });
  await page.goto(X);
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
  await expect.poll(() => sent.length).toBeGreaterThanOrEqual(4);
  // The labels' counts and the candidates go together: the dots need no more.
  // One probe and the ring around the seeds are the first links.
  expect(sent.slice(0, 4)).toEqual([
    "explorer_labels",
    "explorer_seed_candidates",
    "explorer_seed_probe",
    "explorer_ring",
  ]);
});
