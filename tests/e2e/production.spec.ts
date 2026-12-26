import type { Page } from "@playwright/test";
import {
  expect,
  explorer,
  loadContracts,
  mock,
  signIn,
  test,
} from "./support/mock";

// Getting started: loading the workspace's own data, then asking it a
// question, with the next steps under them (Create agent, and Connect
// agent, a prompt that adds the Helix MCP to the user's own agent). Only
// /ask shows them (Founder's page, in the Analyst's chrome), in a card. The
// steps are read from the workspace (an own ontology's current load, then a
// question or a Founder thread); this browser keeps only whether the card
// was minimised. The sample doesn't count as an ontology (sample.spec.ts).

const A = "/ask/ont_acme_contracts";
/** A new chat's composer, centred under its question. */
const composerOf = (page: Page) =>
  page.getByRole("main").getByRole("form", { name: "Message Founder" });
const card = (page: Page) =>
  page.getByRole("region", { name: "Getting started" });
const toggle = (page: Page) =>
  card(page).getByRole("button", { name: /^Getting started/ });
const connect = (page: Page) =>
  card(page).getByRole("button", { name: "Connect agent" });

test("the card's steps follow the workspace: load data, then ask it a question", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 60, agentDeltaMs: 10 });
  await signIn(page);
  await page.setViewportSize({ width: 1800, height: 900 });

  // Nothing of its own loaded yet: the first step is current, and loads the
  // open ontology.
  await page.goto(`${A}?new=1`);
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
  await expect(toggle(page)).toContainText("0 of 2");
  const current = card(page).locator('[aria-current="step"]');
  await expect(current).toContainText("Load your own data");
  await expect(current).toContainText(
    "Your ontology holds nothing yet: load your data into it.",
  );
  await expect(
    current.getByRole("link", { name: "Load data" }),
  ).toHaveAttribute("href", "/ontology/ont_acme_contracts?new-load=1");
  // The second waits for it: its button can't ask yet.
  await expect(card(page).getByRole("listitem")).toHaveText([
    /^1Load your own data/,
    /^2Ask it a question/,
  ]);
  await expect(
    card(page).getByRole("button", { name: "Ask a question" }),
  ).toBeDisabled();

  // Loaded: the second is current, and its button puts the reader in the
  // page's composer.
  await loadContracts(page);
  await page.goto(`${A}?new=1`);
  await expect(toggle(page)).toContainText("1 of 2");
  await expect(card(page)).toContainText("Load your own data (done)");
  await expect(current).toContainText("Ask it a question");
  const box = composerOf(page).getByRole("textbox", { name: "Message" });
  await current.getByRole("button", { name: "Ask a question" }).click();
  await expect(box).toBeFocused();

  // Asked: both done, and it says so at once.
  await box.fill("What ontologies do I have?");
  await composerOf(page)
    .getByRole("button", { name: "Send", exact: true })
    .click();
  await expect(toggle(page)).toContainText("2 of 2");
  await expect(card(page)).toContainText("Ask it a question (done)");
  await expect(current).toHaveCount(0);
  // Read again, both stay done: they are the workspace's.
  await page.goto(`${A}?new=1`);
  await expect(toggle(page)).toContainText("2 of 2");
});

test("its next steps create an agent, or copy the prompt that connects the user's own", async ({
  page,
  context,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await signIn(page);
  await page.setViewportSize({ width: 1800, height: 900 });
  await page.goto(`${A}?new=1`);
  await expect(card(page)).toContainText("Next steps");
  await expect(
    card(page).getByRole("link", { name: "Create agent" }),
  ).toHaveAttribute("href", "/agents/new");

  // The prompt names the workspace and the open ontology, and leaves the
  // card open.
  await connect(page).click();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Copied the prompt" }),
  ).toBeVisible();
  const prompt = await page.evaluate(() => navigator.clipboard.readText());
  expect(prompt).toMatch(/^# Connect my agent to my Helix Foundry ontology\n/);
  expect(prompt).toContain("id `ws_acme`");
  expect(prompt).toContain("id `ont_acme_contracts`");
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");

  // A clipboard that refuses says so.
  await page.evaluate(() => {
    navigator.clipboard.writeText = () =>
      Promise.reject(new Error("not allowed"));
  });
  await connect(page).click();
  await expect(
    page.locator(".hf-toast.is-error").filter({
      hasText: "Couldn’t copy the prompt: allow this site to use the clipboard",
    }),
  ).toBeVisible();

  // Create agent opens a new agent's page.
  await card(page).getByRole("link", { name: "Create agent" }).click();
  await expect(page).toHaveURL(/\/agents\/new$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "New agent" }),
  ).toBeVisible();
});

test("the card minimises, remembered, and floats beside the conversation", async ({
  page,
}) => {
  await signIn(page);
  await page.setViewportSize({ width: 1800, height: 900 });
  await page.goto(`${A}?new=1`);
  const composer = composerOf(page);

  // Open, under the bar's right, beside the column.
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
  await expect(connect(page)).toBeVisible();
  await expect(composer).toBeVisible();
  const box = (await card(page).boundingBox())!,
    column = (await composer.boundingBox())!;
  expect(box.x).toBeGreaterThanOrEqual(column.x + column.width);

  // Minimised to its header, and remembered.
  await toggle(page).click();
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  await expect(toggle(page)).toContainText("0 of 2");
  await expect(connect(page)).toHaveCount(0);
  await page.reload();
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  expect(
    await page.evaluate(() =>
      localStorage.getItem("foundry.getting-started.v1:ws_acme"),
    ),
  ).toBe('{"minimised":true}');
  await toggle(page).click();
  await page.reload();
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
});

test("the card is a box in the top right on a laptop, and a row on a phone", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  const composer = composerOf(page);

  // Wide enough to sit beside the conversation, it starts open, in the
  // corner, clear of a new thread's composer.
  await page.setViewportSize({ width: 1680, height: 900 });
  await page.goto(`${A}?new=1`);
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
  await expect(composer).toBeVisible();
  const box = (await card(page).boundingBox())!;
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
    chip = (await card(page).boundingBox())!;
  expect(chip.x).toBeGreaterThanOrEqual(closed.x + closed.width);
  await toggle(page).click();
  await expect(connect(page)).toBeVisible();
  expect((await composer.boundingBox())!.y).toBe(closed.y);
  await toggle(page).click();

  // On a phone, a row the conversation sits under, open or not.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(`${A}?new=1`);
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
  await toggle(page).click();
  await expect(connect(page)).toBeVisible();
  const row = (await card(page).boundingBox())!;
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
  await expect(card(page)).toHaveCount(0);
  await page.goto("/ontology/new");
  await expect(
    page.getByRole("heading", { level: 1, name: "New ontology" }),
  ).toBeVisible();
  await expect(card(page)).toHaveCount(0);

  await page.evaluate(() =>
    localStorage.setItem("foundry.getting-started.v1:ws_acme", "{not json"),
  );
  await page.setViewportSize({ width: 1800, height: 900 });
  await page.goto(A);
  await expect(toggle(page)).toContainText("0 of 2");
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
});

test("a member is told who loads the data, and copies the prompt too", async ({
  page,
}) => {
  await signIn(page, "alan@example.com");
  await page.setViewportSize({ width: 1800, height: 900 });
  await page.goto(A);
  const current = card(page).locator('[aria-current="step"]');
  await expect(current).toContainText(
    "An owner or admin of this workspace does this.",
  );
  await expect(current.getByRole("link")).toHaveCount(0);
  await expect(connect(page)).toBeVisible();
});
