import type { Page } from "@playwright/test";
import { expect, explorer, loadContracts, signIn, test } from "./support/mock";

// Getting into production: creating an ontology, then querying it through the
// Helix MCP. Acme already has ontologies, so its next step is the MCP prompt.
// Only /ask shows them (Founder's page, in the Analyst's chrome), in a card.
// The sample doesn't count as an ontology (sample.spec.ts).

const A = "/ask/ont_acme_contracts";
/** A new chat's composer, centred under its question. */
const composerOf = (page: Page) =>
  page.getByRole("main").getByRole("form", { name: "Message Founder" });
const production = (page: Page) =>
  page.getByRole("region", { name: "Getting into production" });
const toggle = (page: Page) =>
  production(page).getByRole("button", { name: /^Getting into production/ });

test("the card on /ask copies the prompt, minimises, and floats beside the conversation", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await signIn(page);
  await loadContracts(page);
  await page.setViewportSize({ width: 1800, height: 900 });
  await page.goto(`${A}?new=1`);
  const card = production(page),
    copy = card.getByRole("button", { name: "Copy prompt" }),
    composer = composerOf(page);

  // Open, with the ontology done, under the bar's right, beside the column.
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
  await expect(card).toContainText("1 of 2");
  await expect(card).toContainText("Create an ontology (done)");
  await expect(card.locator('[aria-current="step"]')).toContainText(
    "Query it through the Helix MCP",
  );
  await expect(copy).toBeVisible();
  await expect(composer).toBeVisible();
  const box = (await card.boundingBox())!,
    column = (await composer.boundingBox())!;
  expect(box.x).toBeGreaterThanOrEqual(column.x + column.width);

  // Minimised to its header, and remembered.
  await toggle(page).click();
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  await expect(toggle(page)).toContainText("1 of 2");
  await expect(copy).toHaveCount(0);
  await page.reload();
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  await toggle(page).click();
  await page.reload();
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");

  // The prompt names the workspace and the open ontology; copying marks the
  // step done and leaves the card open.
  await copy.click();
  await expect(page.getByText("Copied the prompt")).toBeVisible();
  const prompt = await page.evaluate(() => navigator.clipboard.readText());
  expect(prompt).toContain("# Get my Helix Foundry ontology into production");
  expect(prompt).toContain("id `ws_acme`");
  expect(prompt).toContain("id `ont_acme_contracts`");
  await expect(card).toContainText("2 of 2");
  await expect(card).toContainText("Query it through the Helix MCP (done)");
  await expect(copy).toBeVisible();

  // Both done, it starts minimised, and the prompt stays a click away.
  await page.reload();
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  await expect(toggle(page)).toContainText("2 of 2");
  await toggle(page).click();
  await expect(copy).toBeVisible();
});

test("the card is a box in the top right on a laptop, and a row on a phone", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  const composer = composerOf(page),
    copy = production(page).getByRole("button", { name: "Copy prompt" });

  // Wide enough to sit beside the conversation, it starts open, in the
  // corner, clear of a new thread's composer.
  await page.setViewportSize({ width: 1680, height: 900 });
  await page.goto(`${A}?new=1`);
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
  await expect(composer).toBeVisible();
  const box = (await production(page).boundingBox())!;
  expect(box.x + box.width).toBeGreaterThan(1640);
  expect(box.width).toBeLessThan(300);
  expect(box.y + box.height).toBeLessThanOrEqual(
    (await composer.boundingBox())!.y,
  );

  // On a laptop it would cover the conversation, so it waits in the corner,
  // and opens over the page.
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(`${A}?new=1`);
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  const closed = (await composer.boundingBox())!,
    chip = (await production(page).boundingBox())!;
  expect(chip.x).toBeGreaterThanOrEqual(closed.x + closed.width);
  await toggle(page).click();
  await expect(copy).toBeVisible();
  expect((await composer.boundingBox())!.y).toBe(closed.y);
  await toggle(page).click();

  // On a phone, a row the conversation sits under, open or not.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(`${A}?new=1`);
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  await toggle(page).click();
  await expect(copy).toBeVisible();
  const row = (await production(page).boundingBox())!;
  expect(row.y + row.height).toBeLessThanOrEqual(
    (await composer.boundingBox())!.y,
  );
  await toggle(page).click();
});

test("only /ask shows it, reading past a value it can't read", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/data");
  await expect(explorer(page)).toBeVisible();
  await expect(production(page)).toHaveCount(0);
  await page.goto("/ontology/new");
  await expect(
    page.getByRole("heading", { level: 1, name: "New ontology" }),
  ).toBeVisible();
  await expect(production(page)).toHaveCount(0);

  await page.evaluate(() =>
    localStorage.setItem("foundry.production.v1:ws_acme", "{not json"),
  );
  await page.setViewportSize({ width: 1800, height: 900 });
  await page.goto(A);
  await expect(toggle(page)).toContainText("1 of 2");
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
});

test("a member copies the prompt too", async ({ page }) => {
  await signIn(page, "alan@example.com");
  await page.setViewportSize({ width: 1800, height: 900 });
  await page.goto(A);
  await expect(
    production(page).getByRole("button", { name: "Copy prompt" }),
  ).toBeVisible();
});
