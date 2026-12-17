import type { Locator, Page } from "@playwright/test";
import { expect, signIn, test } from "./support/mock";

// Settings › Appearance (src/web/areas/workspace/appearance.tsx): the font,
// kept per browser and applied before first paint, with Geist fetched only
// once chosen; the theme, the account menu's own; and the sidebar's page
// previews, which can be turned off, giving the rail's links their titles
// back.

const card = (page: Page) => page.getByTestId("page-preview");
const link = (scope: Locator, name: string) =>
  scope.getByRole("link", { name, exact: true });

/** The first family a next/font variable on <html> names, unquoted. */
const family = (page: Page, variable: string) =>
  page.evaluate(
    (v) =>
      getComputedStyle(document.documentElement)
        .getPropertyValue(v)
        .split(",")[0]!
        .trim()
        .replace(/^['"]|['"]$/g, ""),
    variable,
  );
/** The first family the page's text is set in, unquoted. */
const bodyFamily = (page: Page) =>
  page.evaluate(() =>
    getComputedStyle(document.body)
      .fontFamily.split(",")[0]!
      .trim()
      .replace(/^['"]|['"]$/g, ""),
  );
const dataFont = (page: Page) =>
  page.evaluate(() => document.documentElement.dataset.font ?? null);

async function openAppearance(page: Page) {
  await page.goto("/settings/appearance");
  await expect(
    page.getByRole("heading", { level: 1, name: "Appearance" }),
  ).toBeVisible();
}

test("switches the font, keeps it across a reload, and fetches Geist only once chosen", async ({
  page,
}) => {
  await signIn(page);
  await expect(page).toHaveURL(/\/ask\//);
  const mono = await family(page, "--font-helix-mono"),
    geist = await family(page, "--font-geist-sans"),
    geistMono = await family(page, "--font-geist-mono");
  // Helix Mono by default: its faces are the only ones preloaded, and
  // nothing has fetched Geist.
  expect(await dataFont(page)).toBeNull();
  expect(await bodyFamily(page)).toBe(mono);
  const unloadedGeist = () =>
    page.evaluate(
      (names) =>
        [...document.fonts]
          .filter((f) => names.includes(f.family.replace(/^['"]|['"]$/g, "")))
          .every((f) => f.status === "unloaded"),
      [geist, geistMono],
    );
  expect(await unloadedGeist()).toBe(true);
  const preloaded = await page.evaluate(() =>
    [...document.querySelectorAll('link[rel="preload"][as="font"]')].map(
      (l) => (l as HTMLLinkElement).href,
    ),
  );
  expect(preloaded).toHaveLength(5);

  // First of the Settings panel's pages, under Personal.
  await page.goto("/settings");
  const pages = page
    .getByRole("navigation", { name: "Settings pages" })
    .getByRole("link");
  await expect(pages.nth(0)).toHaveText("Appearance");
  await pages.nth(0).click();
  await expect(page).toHaveURL(/\/settings\/appearance$/);
  await expect(pages.nth(0)).toHaveAttribute("aria-current", "page");
  const helix = page.getByRole("radio", { name: "Helix Mono" }),
    geistCard = page.getByRole("radio", { name: "Geist" });
  await expect(helix).toBeChecked();
  // Each card is set in its own face.
  await expect(page.locator(".wk-font-card--geist")).toHaveCSS(
    "font-family",
    new RegExp(`^"?${geist}`),
  );

  await geistCard.check();
  expect(await dataFont(page)).toBe("geist");
  expect(await bodyFamily(page)).toBe(geist);
  expect(
    await page.evaluate(() =>
      getComputedStyle(document.documentElement)
        .getPropertyValue("--hf-font-mono")
        .trim(),
    ),
  ).toContain(geistMono);
  expect(await page.evaluate(() => localStorage.getItem("foundry.font"))).toBe(
    "geist",
  );

  // Kept across a reload, on <html> before the app hydrates.
  await page.reload();
  expect(await dataFont(page)).toBe("geist");
  await expect(geistCard).toBeChecked();
  expect(await bodyFamily(page)).toBe(geist);

  // Back to Helix Mono: the key goes.
  await helix.check();
  expect(await dataFont(page)).toBeNull();
  expect(await bodyFamily(page)).toBe(mono);
  expect(
    await page.evaluate(() => localStorage.getItem("foundry.font")),
  ).toBeNull();
});

test("Helix Mono's sliders set its letter spacing and width, kept across a reload", async ({
  page,
}) => {
  await signIn(page);
  await openAppearance(page);
  const html = page.locator("html"),
    spacing = page.getByRole("slider", { name: "Letter spacing" }),
    width = page.getByRole("slider", { name: "Text width" }),
    reset = page.getByRole("button", { name: "Reset" }),
    logo = page
      .getByRole("link", { name: "Helix Foundry home" })
      .first()
      .locator(".hf-brand-name");
  // Foundry's defaults: a touch tighter and 4% narrower than the release;
  // the wordmark at the release's width.
  await expect(spacing).toHaveValue("-1");
  await expect(width).toHaveValue("96");
  await expect(reset).toBeDisabled();
  await expect(html).toHaveCSS("font-variation-settings", '"wdth" 96');
  await expect(logo).toHaveCSS("font-variation-settings", '"wdth" 100');
  const fontSize = await html.evaluate((el) =>
    parseFloat(getComputedStyle(el).fontSize),
  );
  await expect(html).toHaveCSS("letter-spacing", `${-0.01 * fontSize}px`);

  await width.fill("104");
  await spacing.fill("2");
  await expect(html).toHaveCSS("font-variation-settings", '"wdth" 104');
  await expect(html).toHaveCSS("letter-spacing", `${0.02 * fontSize}px`);
  await expect(page.getByText("+0.02em", { exact: true })).toBeVisible();
  await expect(logo).toHaveCSS("font-variation-settings", '"wdth" 100');

  // On <html> before the app hydrates.
  await page.reload();
  await expect(width).toHaveValue("104");
  await expect(html).toHaveCSS("font-variation-settings", '"wdth" 104');

  // Geist keeps its own spacing, and the sliders go.
  await page.getByRole("radio", { name: "Geist" }).check();
  await expect(html).toHaveCSS("letter-spacing", "normal");
  await expect(width).toHaveCount(0);
  await page.getByRole("radio", { name: "Helix Mono" }).check();

  await reset.click();
  await expect(width).toHaveValue("96");
  await expect(spacing).toHaveValue("-1");
  expect(
    await page.evaluate(() => [
      localStorage.getItem("foundry.text.width"),
      localStorage.getItem("foundry.text.spacing"),
      document.documentElement.style.length,
    ]),
  ).toEqual([null, null, 0]);
});

test("applies the stored font before first paint, on sign-in too", async ({
  page,
}) => {
  await page.goto("/login");
  const geist = await family(page, "--font-geist-sans");
  await page.evaluate(() => localStorage.setItem("foundry.font", "geist"));
  // Without the app's scripts only the layout's inline script runs: the
  // text is Geist from its first paint.
  await page.route("**/_next/static/**/*.js", (route) => route.abort());
  await page.reload();
  expect(await dataFont(page)).toBe("geist");
  expect(await bodyFamily(page)).toBe(geist);
  // An unknown stored value is Helix Mono.
  await page.evaluate(() => localStorage.setItem("foundry.font", "comic"));
  await page.reload();
  expect(await dataFont(page)).toBeNull();
  await page.unrouteAll();
});

test("a font chosen in one tab shows in another that never offered it", async ({
  page,
  context,
}) => {
  await signIn(page);
  // The other tab sits on Ask and never opens the palette, Appearance or
  // the Explorer.
  const other = await context.newPage();
  await other.goto("/ask");
  await expect(other).toHaveURL(/\/ask\//);
  expect(await dataFont(other)).toBeNull();
  await openAppearance(page);
  await page.getByRole("radio", { name: "Geist" }).check();
  await expect.poll(() => dataFont(other)).toBe("geist");
  await page.getByRole("radio", { name: "Helix Mono" }).check();
  await expect.poll(() => dataFont(other)).toBeNull();
  await other.close();
});

test("switches the font from the command palette", async ({ page }) => {
  await signIn(page);
  await expect(page).toHaveURL(/\/ask\/[^/?]+/);
  await expect(
    page.getByRole("navigation", { name: "Main navigation" }),
  ).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("font");
  // The font in use isn't offered.
  await expect(palette.getByRole("option", { name: /font/ })).toHaveText([
    /Use the Geist font/,
  ]);
  await palette.getByRole("option", { name: /Use the Geist font/ }).click();
  expect(await dataFont(page)).toBe("geist");
  await page.keyboard.press("ControlOrMeta+k");
  await palette.getByRole("combobox").fill("font");
  await palette
    .getByRole("option", { name: /Use the Helix Mono font/ })
    .click();
  expect(await dataFont(page)).toBeNull();
});

test("the theme is the palette's too: a change in either shows in the other", async ({
  page,
}) => {
  await page.emulateMedia({ colorScheme: "light" });
  await signIn(page);
  await openAppearance(page);
  const themes = page.getByRole("radiogroup", { name: "Theme" });
  await expect(themes.getByRole("radio", { name: "System" })).toHaveAttribute(
    "aria-checked",
    "true",
  );
  await themes.getByRole("radio", { name: "Dark" }).click();
  expect(
    await page.evaluate(() => document.documentElement.dataset.theme),
  ).toBe("dark");
  // The palette offers the themes not in use.
  await page.keyboard.press("ControlOrMeta+k");
  const palette = page.getByRole("dialog", { name: "Search your workspace" });
  await palette.getByRole("combobox").fill("theme");
  await expect(
    palette.getByRole("option", { name: /Use the dark theme/ }),
  ).toHaveCount(0);
  await palette.getByRole("option", { name: /Use the light theme/ }).click();
  await expect(themes.getByRole("radio", { name: "Light" })).toHaveAttribute(
    "aria-checked",
    "true",
  );
  expect(await page.evaluate(() => localStorage.getItem("foundry.theme"))).toBe(
    "light",
  );
});

test("page previews can be turned off, giving the rail its titles back, in every tab", async ({
  page,
  context,
}) => {
  await signIn(page);
  await openAppearance(page);
  const sidebar = page.locator("aside.hf-sidebar");
  const toggle = page.getByRole("switch", {
    name: "Show page previews when resting on the sidebar",
  });
  await expect(toggle).toBeChecked();
  // On: resting on a section shows its card.
  await link(sidebar, "Dashboards").hover();
  await expect(card(page)).toBeVisible();
  await page.mouse.move(800, 600);
  await expect(card(page)).toHaveCount(0);

  // Another tab follows the change.
  const other = await context.newPage();
  await other.goto("/data/databases");
  const rail = other.locator("aside.hf-sidebar.is-rail");
  await expect(rail).toBeVisible();
  await expect(link(rail, "Connectors")).not.toHaveAttribute("title", /./);

  await toggle.uncheck();
  expect(
    await page.evaluate(() => localStorage.getItem("foundry.sidebar.previews")),
  ).toBe("off");
  await link(sidebar, "Dashboards").hover();
  await page.waitForTimeout(600);
  await expect(card(page)).toHaveCount(0);
  await expect(link(rail, "Connectors")).toHaveAttribute("title", "Connectors");
  await link(rail, "Dashboards").hover();
  await other.waitForTimeout(600);
  await expect(card(other)).toHaveCount(0);

  // Kept across a reload; on again, the card is back and the title goes.
  await other.reload();
  await expect(link(rail, "Connectors")).toHaveAttribute("title", "Connectors");
  await page.mouse.move(800, 600);
  await toggle.check();
  expect(
    await page.evaluate(() => localStorage.getItem("foundry.sidebar.previews")),
  ).toBeNull();
  await expect(link(rail, "Connectors")).not.toHaveAttribute("title", /./);
  await link(sidebar, "Dashboards").hover();
  await expect(card(page)).toBeVisible();
  await other.close();
});
