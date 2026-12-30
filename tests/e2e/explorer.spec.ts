import type { Page, Route } from "@playwright/test";
import {
  CONTRACT,
  expect,
  file,
  loadContracts,
  mock,
  readName,
  signIn,
  test,
  uploadInData,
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
  for (const width of [1440, 1200, 1120, 1024, 900, 860]) {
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
    // Nor is the load past what scrolls, until there is no more to give up.
    if (width > 860)
      expect(
        await bar
          .locator(".ex-top-lead")
          .evaluate((el) => el.scrollWidth - el.clientWidth),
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

/** How many pixels of two PNGs of one size (base64) differ beyond an antialiased edge's rounding. */
const differing = (page: Page, a: string, b: string) =>
  page.evaluate(
    async (pngs) => {
      const [x, y] = await Promise.all(
        pngs.map(async (png) => {
          const image = new Image();
          image.src = `data:image/png;base64,${png}`;
          await image.decode();
          const context = new OffscreenCanvas(
            image.width,
            image.height,
          ).getContext("2d")!;
          context.drawImage(image, 0, 0);
          return context.getImageData(0, 0, image.width, image.height).data;
        }),
      );
      let count = 0;
      for (let i = 0; i < x!.length; i += 4)
        if ([0, 1, 2].some((c) => Math.abs(x![i + c]! - y![i + c]!) > 24))
          count += 1;
      return count;
    },
    [a, b],
  );

test("comes back to the graph as it was left, and reads it again after Reload", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  let sent: string[] = [],
    refuse: ((route: Route) => Promise<void>) | null = null;
  await page.route("**/databases:query-read", async (route) => {
    sent.push(readName(route.request()));
    await (refuse ? refuse(route) : route.continue());
  });
  await page.goto(X);
  const jump = page.getByRole("combobox", { name: "Jump to a node" }),
    inspector = page.getByRole("complementary", { name: "Inspector" }),
    subject = inspector.locator(".ex-subject-title"),
    area = page.locator(".ex-canvas-area");
  await expect(page.getByRole("button", { name: "Show more" })).toBeVisible({
    timeout: 20_000,
  });
  // A node the first view doesn't hold, so what is on the canvas is the
  // reader's own.
  await jump.fill("Yarrowby");
  await jump.press("Enter");
  await page
    .getByRole("option", { name: /Yarrowby Farms LLC/ })
    .first()
    .click();
  await expect(subject).toHaveText("Yarrowby Farms LLC");
  await expect(inspector).toContainText("billed_to");
  await page.mouse.move(0, 0);
  // Its picture once it holds still: the nodes' places and the camera.
  const canvas = page.locator(".ex-canvas-surface"),
    picture = async () => (await canvas.screenshot()).toString("base64");
  const still = async () => {
    let last = "";
    await expect
      .poll(
        async () => {
          const now = await picture(),
            same = now === last;
          last = now;
          return same;
        },
        { intervals: [500], timeout: 20_000 },
      )
      .toBe(true);
    return last;
  };
  const left = await still(),
    held = (await graph(page).getAttribute("aria-label"))!;

  // Its page, then Back: the same picture, with one read (the counts, which
  // say too that the database is still the reader's).
  await inspector.getByRole("button", { name: /^More/ }).click();
  await page.getByRole("menuitem", { name: /Open its page/ }).click();
  await expect(page).toHaveURL(/\/entities\//);
  await expect(
    page.getByRole("heading", { level: 1, name: "Yarrowby Farms LLC" }),
  ).toBeVisible();
  sent = [];
  await page.goBack();
  await expect(graph(page)).toHaveAttribute("aria-label", held);
  await expect(subject).toHaveText("Yarrowby Farms LLC");
  await page.mouse.move(0, 0);
  expect(await differing(page, left, await still())).toBe(0);
  expect(sent).toEqual(["explorer_label_counts"]);

  // Records and back too.
  await page.getByRole("radio", { name: "Records" }).click();
  await expect(page.getByRole("list", { name: "Types" })).toBeVisible();
  sent = [];
  await page.getByRole("radio", { name: "Graph" }).click();
  await expect(graph(page)).toHaveAttribute("aria-label", held);
  await expect(subject).toHaveText("Yarrowby Farms LLC");
  await expect.poll(() => sent).toEqual(["explorer_label_counts"]);

  // Reload reads it from the start, and that graph is the one kept.
  await page.getByRole("button", { name: "Reload from the database" }).click();
  await expect.poll(() => sent).toContain("explorer_seed_candidates");
  await expect(page.getByRole("button", { name: "Show more" })).toBeVisible({
    timeout: 20_000,
  });
  await expect(area).toHaveAttribute("data-isolated", "0");
  const reloaded = (await graph(page).getAttribute("aria-label"))!;
  expect(reloaded).not.toBe(held);

  // Someone who may no longer read the database sees none of it.
  await page.getByRole("radio", { name: "Records" }).click();
  await expect(page.getByRole("list", { name: "Types" })).toBeVisible();
  refuse = (route) =>
    route.fulfill({
      status: 403,
      contentType: "application/json",
      body: JSON.stringify({ code: 7, message: "permission denied" }),
    });
  await page.getByRole("radio", { name: "Graph" }).click();
  await expect(
    page.getByRole("heading", {
      name: "You don’t have read access to this database",
    }),
  ).toBeVisible();
  await expect(graph(page)).toHaveCount(0);
});

test("reads the graph again once a job on its load ended while it was left", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await page.goto(X);
  await expect(page.getByRole("button", { name: "Show more" })).toBeVisible({
    timeout: 20_000,
  });
  const labels = page.getByRole("complementary", { name: "Labels" });
  await expect(labels).not.toContainText("Contract");
  await page.getByRole("radio", { name: "Records" }).click();
  const types = page.getByRole("list", { name: "Types" });
  await expect(types).toContainText("Customer64");

  // Another tab uploads a contract, which the current load reads in place.
  const other = await page.context().newPage();
  await uploadInData(other, [file("contract.md", CONTRACT)]);
  await other.close();
  await expect(async () => {
    await page.evaluate(() =>
      window.dispatchEvent(new Event("visibilitychange")),
    );
    await expect(types).toContainText("Contract1", { timeout: 1_000 });
  }).toPass({ timeout: 30_000 });
  await page.getByRole("radio", { name: "Graph" }).click();
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
  await expect(labels).toContainText("Contract", { timeout: 15_000 });
  // Its node is on the canvas: the graph was read from the start.
  await expect(
    labels.getByRole("button", { name: /^Contract node label, 1 loaded/ }),
  ).toBeVisible({ timeout: 15_000 });
});

test("reads a graph that came back again when the loads list, read behind it, says a job ended", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await page.goto(X);
  await expect(page.getByRole("button", { name: "Show more" })).toBeVisible({
    timeout: 20_000,
  });
  const labels = page.getByRole("complementary", { name: "Labels" });
  await page.getByRole("radio", { name: "Records" }).click();
  await expect(page.getByRole("list", { name: "Types" })).toContainText(
    "Customer64",
  );

  // Another tab uploads a contract, and this one, never focused, still holds
  // the loads as they were.
  const other = await page.context().newPage();
  await uploadInData(other, [file("contract.md", CONTRACT)]);
  await other.goto(`${X}/records`);
  await expect(async () => {
    await other.reload();
    await expect(other.getByRole("list", { name: "Types" })).toContainText(
      "Contract1",
      { timeout: 2_000 },
    );
  }).toPass({ timeout: 30_000 });
  await other.close();
  const types = page.getByRole("list", { name: "Types" });
  await expect(types).not.toContainText("Contract1");
  await page.getByRole("radio", { name: "Graph" }).click();
  await expect(
    labels.getByRole("button", { name: /^Contract node label, 1 loaded/ }),
  ).toBeVisible({ timeout: 15_000 });
});

test("Clear before the labels are counted leaves the canvas empty and the counts coming", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  let release = () => {};
  const held = new Promise<void>((resolve) => (release = resolve)),
    sent: string[] = [];
  await page.route("**/databases:query-read", async (route) => {
    const name = readName(route.request());
    sent.push(name);
    if (name === "explorer_labels") await held;
    await route.continue();
  });
  await page.goto(X);
  await expect(graph(page)).toHaveAttribute("aria-label", /: 20 nodes/, {
    timeout: 15_000,
  });
  await expect.poll(() => sent).toContain("explorer_seed_probe");
  await page.getByRole("button", { name: "Clear", exact: true }).click();
  await expect(graph(page)).toHaveAttribute("aria-label", /: 0 nodes/);
  release();
  // The counts arrive, and nothing of the first view lands on the canvas.
  await expect(
    page
      .getByRole("complementary", { name: "Labels" })
      .getByRole("button", { name: /^Customer node label/ }),
  ).toContainText("64");
  await page.waitForTimeout(1_000);
  await expect(graph(page)).toHaveAttribute("aria-label", /: 0 nodes/);
  expect(sent).not.toContain("explorer_ring");
});
