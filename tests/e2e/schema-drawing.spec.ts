import type { Page, Route } from "@playwright/test";
import {
  expect,
  loadVersion3,
  makeContractsCurrent,
  mock,
  signIn,
  test,
} from "./support/mock";

// How an ontology's overview and a version's page arrive: the schema drawn
// whole within a second whatever its size, nothing under it or in it moving
// as the rest of the page is read, and what is out of sight not read yet.

const O = "/ontology/ont_acme_contracts",
  SALES = "/ontology/ont_acme_sales";
const main = (page: Page) => page.getByRole("main");
const card = (page: Page, name: string) =>
  main(page)
    .locator(".so-node")
    .filter({
      has: page.getByRole("heading", { level: 3, name, exact: true }),
    });
const pill = (page: Page, name: string) =>
  main(page).getByRole("button", { name, exact: true });

/** Holds every GET of `url` until the returned function is called. */
async function hold(page: Page, url: string | RegExp) {
  let release = () => {};
  const held = new Promise<void>((done) => (release = done));
  await page.route(url, async (route: Route) => {
    if (route.request().method() === "GET") await held;
    // The page may have gone meanwhile.
    await route.continue().catch(() => {});
  });
  return release;
}
/** Where each card and link name of the schema is, by its text. */
const places = (page: Page) =>
  main(page)
    .locator(".so-node, .so-pill")
    .evaluateAll((els) =>
      els.map((el) => {
        const { x, y } = el.getBoundingClientRect();
        return [
          el.querySelector("h3")?.textContent ?? el.getAttribute("aria-label"),
          Math.round(x),
          Math.round(y),
        ];
      }),
    );

test("draws a schema of 60 types whole within a second", async ({ page }) => {
  await signIn(page);
  const types = Array.from({ length: 60 }, (_, i) => `T${i}`);
  const links = types
    .slice(1)
    .map((from, i) => [from, types[Math.floor(i / 4)]] as const);
  await page.route(
    "**/papi/v1/workspaces/*/foundry/ontologies/ont_acme_sales/versions/ver_sales_1",
    async (route) => {
      const answer = await route.fetch(),
        body = await answer.json();
      body.version.definition.ontology_toml = [
        'version = "draft"',
        ...types.map(
          (t) => `[types.${t}]\ndescription = "One of many."\nprops = {}`,
        ),
        ...links.map(
          ([from, to]) =>
            `[links.${from}_of]\nfrom = "${from}"\nto = "${to}"\ncardinality = "one"`,
        ),
      ].join("\n\n");
      await route.fulfill({ response: answer, json: body });
    },
  );
  // Each entrance's end, in ms after it was mounted, read as the schema is.
  await page.addInitScript(() => {
    const ends: number[] = [];
    Object.assign(window, { ends });
    new MutationObserver((_, observer) => {
      const stage = document.querySelector("main .so-stage .so-pill");
      if (!stage) return;
      observer.disconnect();
      for (const a of document
        .querySelector("main .so-stage")!
        .getAnimations({ subtree: true }))
        if (a instanceof CSSAnimation)
          ends.push(Number(a.effect!.getComputedTiming().endTime));
    }).observe(document, { childList: true, subtree: true });
  });
  await page.goto(`${SALES}/versions/ver_sales_1`);
  await expect(main(page).locator(".so-node")).toHaveCount(60);
  const ends = await page.evaluate(
    () => (window as unknown as { ends: number[] }).ends,
  );
  // Every card, and each link's line, arrowhead and name.
  expect(ends).toHaveLength(60 + 3 * 59);
  expect(Math.max(...ends)).toBeLessThanOrEqual(1000);
});

test("lights what a card or a link's name joins, and nothing else, by pointer and keyboard", async ({
  page,
}) => {
  await signIn(page);
  await page.goto(O);
  const lit = async () =>
    main(page)
      .locator("[data-hot]:is(.so-node, .so-pill)")
      .evaluateAll((els) =>
        els
          .map(
            (el) =>
              el.querySelector("h3")?.textContent ??
              el.getAttribute("aria-label"),
          )
          .sort(),
      );
  await expect(card(page, "Invoice")).toBeVisible();
  expect(await lit()).toEqual([]);
  // A link's name lights itself, its line and the two cards it joins.
  await pill(page, "Charge pays Invoice").hover();
  await expect.poll(lit).toEqual(["Charge", "Charge pays Invoice", "Invoice"]);
  await expect(main(page).locator(".so-edge[data-hot]")).toHaveCount(1);
  await expect(main(page).locator(".so-pills")).toHaveAttribute("data-lit", "");
  // A card lights itself and its links.
  await card(page, "Charge").hover();
  await expect.poll(lit).toContain("Charge pays Invoice");
  expect(await lit()).not.toContain("Invoice");
  // Off it, nothing is lit.
  await page.getByRole("heading", { level: 1 }).hover();
  await expect.poll(lit).toEqual([]);
  await expect(main(page).locator("[data-lit]")).toHaveCount(0);
  // The keyboard's focus does the same.
  await pill(page, "Charge pays Invoice").focus();
  await expect.poll(lit).toEqual(["Charge", "Charge pays Invoice", "Invoice"]);
  await expect(
    pill(page, "Charge pays Invoice").getByRole("tooltip"),
  ).toBeAttached();
});

test("keeps every card in place as its sources' names arrive, and shows no raw id meanwhile", async ({
  page,
}) => {
  await signIn(page);
  const release = await hold(page, /\/foundry\/connectors(\?|$)/);
  await page.goto(`${SALES}/versions/ver_sales_1`);
  await expect(card(page, "Person")).toBeVisible();
  const stats = main(page).locator(".so-stats");
  await expect(stats).toContainText(/^1 table from sources, condensed into/);
  await expect(card(page, "Person")).not.toContainText(/src_|Unknown source/);
  // Once its entrance is over.
  await page.waitForTimeout(1200);
  const before = await places(page);
  release();
  await expect(stats).toContainText("1 table from 1 source");
  await expect(card(page, "Person")).toContainText("Shop database");
  expect(await places(page)).toEqual(before);
});

test("names no source unknown while the generation that drafted its table is read", async ({
  page,
}) => {
  await signIn(page);
  // The connection no longer syncs the table: the generation alone names it.
  await page.route(/\/foundry\/connectors(\?|$)/, async (route) => {
    const answer = await route.fetch(),
      body = await answer.json();
    for (const c of body.connectors) c.tables = [];
    await route.fulfill({ response: answer, json: body });
  });
  const listed = page.waitForResponse(/\/foundry\/connectors(\?|$)/);
  const release = await hold(page, /\/generations\/[^/?]+$/);
  await page.goto(`${SALES}/versions/ver_sales_1`);
  await listed;
  await expect(card(page, "Person")).toContainText("Loading its name");
  await page.waitForTimeout(500);
  await expect(card(page, "Person")).not.toContainText(/src_|Unknown source/);
  release();
  await expect(card(page, "Person")).toContainText("Shop database");
  await expect(card(page, "Person")).not.toContainText("Loading its name");
});

test("a subgraph opened from its card leaves no line dimmed behind it", async ({
  page,
}) => {
  await mock.configure({ subgraphFixture: true });
  await signIn(page);
  await page.goto("/ontology/ont_acme_areas");
  // By the keyboard: no pointer rests on what is drawn next.
  const core = card(page, "core");
  await core.getByRole("link").first().focus();
  await expect(main(page).locator("[data-lit]")).toHaveCount(2);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/subgraph=core/);
  await expect(card(page, "Contract")).toBeVisible();
  await expect(core).toHaveCount(0);
  await expect(main(page).locator("[data-lit]")).toHaveCount(0);
});

test("a version's changes take a row of their own from the start: the graph never moves", async ({
  page,
}) => {
  await signIn(page);
  for (const viewport of [
    { width: 1440, height: 900 },
    { width: 390, height: 844 },
  ]) {
    await page.setViewportSize(viewport);
    const base = await hold(page, /\/versions\/ver_sales_2$/),
      generation = await hold(page, /\/generations\/[^/?]+$/);
    await page.goto(`${SALES}/versions/ver_sales_1`);
    const frame = main(page).locator(".so-frame");
    await expect(card(page, "Person")).toBeVisible();
    const changes = main(page).getByRole("region", { name: "Changes" });
    await expect(changes.getByRole("status")).toHaveAccessibleName(
      "Loading what changed",
    );
    const row = await changes.boundingBox();
    // The generation's title may wrap the header, above both: the graph
    // stays where the row leaves it.
    generation();
    base();
    await expect(changes.getByText("6 removed")).toBeVisible();
    await expect(changes.getByText("1 changed")).toBeVisible();
    const after = await changes.boundingBox();
    expect(after!.height).toBe(row!.height);
    const box = await frame.boundingBox();
    expect(box!.y).toBeGreaterThan(after!.y + after!.height);
    await page.unrouteAll({ behavior: "ignoreErrors" });
  }
});

test("offers a version to review from the list, and Make current once its definition is read", async ({
  page,
}) => {
  await signIn(page);
  const release = await hold(page, /\/versions\/ver_seed_3$/);
  await page.goto(O);
  const review = main(page)
    .locator(".on-card")
    .filter({ hasText: "Version 3 is ready to review" });
  await expect(review.getByRole("link", { name: "Review" })).toBeVisible();
  await expect(card(page, "Invoice")).toBeVisible();
  const make = review.getByRole("button", { name: "Make current" });
  await expect(make).toBeDisabled();
  const before = await review.boundingBox();
  release();
  await expect(make).toBeEnabled();
  expect(await review.boundingBox()).toEqual(before);
});

test("counts what the loads hold only as they come near the screen, and at #loads", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await makeContractsCurrent(page);
  await loadVersion3(page);
  // The counts' reads: of every label the load's version declares at once.
  const counts: string[] = [];
  page.on("request", (r) => {
    if (r.url().includes("databases:query-read")) counts.push(r.postData()!);
  });
  await page.goto(O);
  await expect(card(page, "Customer")).toBeVisible();
  const grid = page.getByRole("grid", { name: "Loads" });
  await expect(grid).toBeAttached();
  const column = await grid
    .getByRole("columnheader", { name: "Nodes" })
    .getAttribute("aria-colindex");
  const nodes = grid.locator(`[role=gridcell][aria-colindex="${column}"]`);
  await page.waitForTimeout(1000);
  expect(counts).toEqual([]);
  await expect(grid).toContainText("…");
  await grid.scrollIntoViewIfNeeded();
  await expect(nodes).toHaveText(/^[\d,]+$/, { timeout: 15_000 });
  expect(counts.length).toBeGreaterThan(0);

  // A link to the loads brings them on screen, and counts them wherever what
  // arrives above them then puts them: here nothing says they are near.
  await page.addInitScript(() => {
    IntersectionObserver.prototype.observe = () => {};
  });
  await page.goto("/data");
  await page.goto(`${O}#loads`);
  await expect(
    page.getByRole("heading", { level: 2, name: "Data loads" }),
  ).toBeInViewport();
  await expect(nodes).toHaveText(/^[\d,]+$/, { timeout: 15_000 });
});
