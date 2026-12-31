import type { Locator, Page } from "@playwright/test";
import { expect, signIn, signInToNewWorkspace, test } from "./support/mock";

// The sidebar's page previews (src/web/shell/page-preview.tsx): resting on a
// section's link shows the page it opens, live and in miniature, beside it;
// the card opens that page, Escape closes it, the keyboard's focus shows it
// too, the rail has it; a touch screen, the phone's drawer and onboarding
// don't. A previewed page leaves no trace: the title, the address, what the
// browser stores and what is sent stay as they were.

const sidebar = (page: Page) => page.locator("aside.hf-sidebar");
const card = (page: Page) => page.getByTestId("page-preview");
/**
 * The page in the card, in miniature: the one it shows (it keeps each
 * section's page, hidden, once rendered).
 */
const miniature = (page: Page) =>
  card(page).locator(".hf-preview-frame:visible");

/** What a preview must leave as it was. */
async function traces(page: Page) {
  return page.evaluate(() => ({
    title: document.title,
    href: location.href,
    local: Object.entries(localStorage).sort(),
    session: Object.entries(sessionStorage).sort(),
  }));
}

/** Once what the sidebar loads after the page is in, and keeps its state. */
const settled = (page: Page) => page.waitForLoadState("networkidle");

/** Every request from now on that changes something, or reaches Databuddy. */
function sends(page: Page) {
  const sent: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (
      (url.pathname.startsWith("/papi") && request.method() !== "GET") ||
      url.hostname.endsWith("databuddy.cc")
    )
      sent.push(`${request.method()} ${url.pathname}`);
  });
  return sent;
}

/** Whether the focus is inside the card. */
const focusInCard = (page: Page) =>
  page.evaluate(
    () => !!document.activeElement?.closest("[data-testid=page-preview]"),
  );

async function openDashboards(page: Page) {
  await signIn(page);
  await expect(page).toHaveURL(/\/ask\//);
  await page.goto("/dashboards");
  await expect(
    page.getByRole("heading", { level: 1, name: "Dashboards" }),
  ).toBeVisible();
  await expect(page).toHaveTitle(/^Dashboards/);
}

const link = (scope: Locator, name: string) =>
  scope.getByRole("link", { name, exact: true });

test("resting on a section shows its page, inert, and leaves no trace until the card is clicked", async ({
  page,
}) => {
  await openDashboards(page);
  // A sidebar link clicked keeps the focus, as Chrome leaves it.
  await link(sidebar(page), "Dashboards").click();
  await expect(link(sidebar(page), "Dashboards")).toBeFocused();
  await settled(page);
  const before = await traces(page),
    sent = sends(page);
  await link(sidebar(page), "Agents").hover();
  await expect(card(page)).toBeVisible();
  await expect(card(page)).toContainText("Agents");
  await expect(card(page)).toContainText("Opens your agents");
  // /agents opens a new agent's page, in the card too.
  await expect(miniature(page).locator("h1")).toHaveText("New agent");
  // The page in it is shown, not open: inert. The card is the pointer's
  // (the sidebar's link is the accessible one): hidden from assistive tech,
  // and no link of its own in the page's.
  await expect(miniature(page)).toHaveAttribute("inert", "");
  await expect(card(page)).toHaveAttribute("aria-hidden", "true");
  await expect(page.getByRole("link", { name: "Open Agents" })).toHaveCount(0);
  // It sits right of the sidebar, level with the link.
  const [side, box, item] = await Promise.all([
    sidebar(page).boundingBox(),
    card(page).boundingBox(),
    link(sidebar(page), "Agents").boundingBox(),
  ]);
  expect(box!.x).toBeGreaterThanOrEqual(side!.x + side!.width);
  expect(box!.x).toBeLessThan(side!.x + side!.width + 24);
  expect(box!.y).toBeLessThan(item!.y + item!.height);
  expect(box!.y + box!.height).toBeGreaterThan(item!.y);

  // The new agent's page focuses its composer: not in a preview.
  await expect(
    miniature(page).locator('textarea[aria-label="Message"]'),
  ).toBeVisible();
  expect(await focusInCard(page)).toBe(false);
  // Ontologies opens the ontology last opened: the preview follows it.
  await link(sidebar(page), "Ontologies").hover();
  await expect(miniature(page).locator("h1")).toHaveText("Customer contracts");
  // A page's keys aren't the previewed page's.
  await page.keyboard.press("]");
  await page.keyboard.press("[");
  await page.keyboard.press("/");
  await page.waitForTimeout(800);
  expect(await traces(page)).toEqual(before);
  expect(sent).toEqual([]);
  expect(await focusInCard(page)).toBe(false);

  // The pointer reaches the card, which stays, and opens the section, also
  // pressed a while (the press takes the focus from the sidebar's link).
  await card(page).hover();
  await page.waitForTimeout(400);
  await expect(card(page)).toBeVisible();
  await page.mouse.down();
  await page.waitForTimeout(400);
  await expect(card(page)).toBeVisible();
  await page.mouse.up();
  await expect(page).toHaveURL(/\/ontology\/ont_acme_contracts$/);
  await expect(card(page)).toHaveCount(0);
  await expect(
    page.getByRole("heading", { level: 1, name: "Customer contracts" }),
  ).toBeVisible();
});

test("opens after a moment, switches after a shorter one, and closes on Escape, on leaving and from the keyboard", async ({
  page,
}) => {
  await openDashboards(page);
  await settled(page);
  const before = await traces(page),
    sent = sends(page);
  // A pointer passing over opens nothing.
  await link(sidebar(page), "Agents").hover();
  await page.mouse.move(700, 400);
  await page.waitForTimeout(500);
  await expect(card(page)).toHaveCount(0);
  // Resting does; another link then switches after a shorter rest.
  await link(sidebar(page), "Agents").hover();
  await expect(card(page)).toBeVisible();
  await link(sidebar(page), "Settings").hover();
  await expect(card(page)).toContainText("Opens workspace settings", {
    timeout: 400,
  });
  // Settings opens on General.
  await expect(miniature(page).locator("h1")).toHaveText("General");
  await page.waitForTimeout(800);
  expect(await traces(page)).toEqual(before);
  expect(sent).toEqual([]);
  await page.keyboard.press("Escape");
  await expect(card(page)).toHaveCount(0);
  // The rows a pointer crosses on its way to the card switch nothing.
  await link(sidebar(page), "Dashboards").hover();
  await expect(card(page)).toContainText("Opens your dashboards");
  const thumb = (await miniature(page).boundingBox())!;
  await page.mouse.move(thumb.x + thumb.width / 2, thumb.y + thumb.height / 2, {
    steps: 12,
  });
  await page.waitForTimeout(400);
  await expect(card(page)).toContainText("Opens your dashboards");
  // Leaving the link and the card closes it.
  await page.mouse.move(900, 700);
  await expect(card(page)).toHaveCount(0);

  // The keyboard's focus shows it as well, beside the focused link; Escape
  // during the wait stops it opening. New chat, above the sections, has
  // none.
  await page.goto("/agents");
  await expect(page).toHaveURL(/\/agents\/new$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "New agent" }),
  ).toBeVisible();
  await settled(page);
  const atAgents = await traces(page),
    sentAtAgents = sends(page);
  await page.getByRole("link", { name: "New chat" }).focus();
  await page.waitForTimeout(500);
  await expect(card(page)).toHaveCount(0);
  // Ontologies, Agents, then Dashboards.
  await page.keyboard.press("Tab");
  await page.keyboard.press("Tab");
  await page.keyboard.press("Tab");
  await expect(link(sidebar(page), "Dashboards")).toBeFocused();
  await expect(miniature(page).locator("h1")).toHaveText("Dashboards");
  await page.waitForTimeout(800);
  expect(await traces(page)).toEqual(atAgents);
  expect(sentAtAgents).toEqual([]);
  await page.keyboard.press("Escape");
  await expect(card(page)).toHaveCount(0);
  await expect(link(sidebar(page), "Dashboards")).toBeFocused();
  await page.keyboard.press("Tab");
  await page.keyboard.press("Escape");
  await page.waitForTimeout(500);
  await expect(card(page)).toHaveCount(0);
  // Enter on the link is the way in from the keyboard; on the page already
  // open it closes the card.
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Shift+Tab");
  await expect(link(sidebar(page), "Agents")).toBeFocused();
  await expect(card(page)).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(card(page)).toHaveCount(0);
  await expect(page).toHaveURL(/\/agents\/new$/);
  await page.keyboard.press("Tab");
  await expect(card(page)).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/dashboards$/);
  await expect(card(page)).toHaveCount(0);
});

test("the rail previews its sections, in place of their tooltips", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data/databases");
  const rail = page.locator("aside.hf-sidebar.is-rail");
  await expect(rail).toBeVisible();
  await expect(page).toHaveTitle(/^Databases/);
  const connectors = link(rail, "Connectors");
  await expect(connectors).not.toHaveAttribute("title", /./);
  await settled(page);
  const before = await traces(page),
    sent = sends(page);
  await connectors.hover();
  await expect(card(page)).toBeVisible();
  await expect(miniature(page).locator("h1")).toHaveText("Connectors");
  // Clear of the rail.
  const [side, box] = await Promise.all([
    rail.boundingBox(),
    card(page).boundingBox(),
  ]);
  expect(box!.x).toBeGreaterThanOrEqual(side!.x + side!.width);
  await page.waitForTimeout(800);
  expect(await traces(page)).toEqual(before);
  expect(sent).toEqual([]);
  await card(page).click();
  await expect(page).toHaveURL(/\/data$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Connectors" }),
  ).toBeVisible();
});

test("a touch screen shows no previews", async ({ browser }) => {
  const context = await browser.newContext({
    viewport: { width: 1280, height: 800 },
    isMobile: true,
    hasTouch: true,
  });
  const page = await context.newPage();
  await signIn(page);
  await page.goto("/dashboards");
  await expect(
    page.getByRole("heading", { level: 1, name: "Dashboards" }),
  ).toBeVisible();
  expect(
    await page.evaluate(
      () => matchMedia("(hover: hover) and (pointer: fine)").matches,
    ),
  ).toBe(false);
  await link(sidebar(page), "Agents").hover();
  await page.waitForTimeout(600);
  await expect(card(page)).toHaveCount(0);
  // The rail's links keep their titles there, beside their hidden names.
  await page.goto("/data/databases");
  const rail = page.locator("aside.hf-sidebar.is-rail");
  await expect(rail).toBeVisible();
  await expect(link(rail, "Connectors")).toHaveAttribute("title", "Connectors");
  await link(rail, "Dashboards").hover();
  await page.waitForTimeout(600);
  await expect(card(page)).toHaveCount(0);
  await context.close();
});

test("the phone's drawer shows no previews", async ({ page }) => {
  await signIn(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/dashboards");
  await page.getByRole("button", { name: "Open navigation" }).click();
  const drawer = page.getByRole("dialog", { name: "Navigation" });
  await link(drawer, "Agents").hover();
  await page.waitForTimeout(600);
  await expect(card(page)).toHaveCount(0);
});

test("onboarding shows no previews", async ({ page }) => {
  await signInToNewWorkspace(page);
  await link(sidebar(page), "Get started").hover();
  await page.waitForTimeout(600);
  await expect(card(page)).toHaveCount(0);
});
