import { expect, signIn, test } from "./support/mock";

// Settings › Threads' Answers (src/web/areas/workspace/answers.tsx): how the
// workspace's answers read. Owners and admins save its language, length,
// style note and compact agents' cards; everyone else reads them.

test("an owner saves how answers read, and it is kept", async ({ page }) => {
  await signIn(page);
  await page.goto("/settings/threads");
  // Threads holds Founder's auto-settle, then the workspace's Answers.
  await expect(
    page.getByRole("heading", { level: 1, name: "Threads" }),
  ).toBeVisible();
  await expect(page.locator(".wk-settings h3, .wk-settings h2")).toContainText([
    "Auto-settle",
    "Answers",
  ]);
  await expect(page.getByText(/agents’ through the Helix MCP\./)).toBeVisible();
  const save = page.getByRole("button", { name: "Save", exact: true });
  await expect(save).toBeDisabled();

  await page.getByRole("combobox", { name: "Language" }).click();
  await page.getByRole("option", { name: "Another language…" }).click();
  const tag = page.getByLabel("Language tag");
  await tag.fill("klingon");
  await expect(
    page.getByText("That isn’t a known language’s tag, such as fr or pt-BR."),
  ).toBeVisible();
  await expect(save).toBeDisabled();
  await tag.fill("fr-ca");
  await expect(page.getByText("Canadian French (fr-CA)")).toBeVisible();

  await page.getByRole("radio", { name: "Short" }).click();
  await expect(page.getByText(/About 60 words/)).toBeVisible();
  const note = page.getByLabel("Style note");
  await note.fill("x".repeat(301));
  await expect(page.getByText("1 characters too long.")).toBeVisible();
  await expect(save).toBeDisabled();
  await note.fill("Lead with the figure.\nThen the rest.");
  await expect(
    page.getByText("Keep the note to one line, without control characters."),
  ).toBeVisible();
  await expect(save).toBeDisabled();
  await note.fill("Use our product names.");
  await expect(page.getByText("278 characters left.")).toBeVisible();
  await page
    .getByRole("switch", { name: "Compact answer cards for agents" })
    .check();
  // While the save is under way, no field changes, the length included.
  let release!: () => void;
  const held = new Promise<void>((resolve) => (release = resolve));
  await page.route("**/foundry/answer-settings", async (route) => {
    if (route.request().method() === "GET") return route.continue();
    await held;
    await route.continue();
  });
  await save.click();
  await expect(page.getByRole("radio", { name: "Detailed" })).toBeDisabled();
  await expect(page.getByLabel("Style note")).toBeDisabled();
  release();
  // Once the save has answered: its handler continues the request, and an
  // unroute before that falls the request back and fails its continue.
  await expect(page.getByText("Answer settings saved")).toBeVisible();
  await page.unroute("**/foundry/answer-settings");
  await expect(page.getByRole("radio", { name: "Detailed" })).toBeEnabled();
  await expect(save).toBeDisabled();
  await expect(page.getByText(/Last changed on/)).toBeVisible();

  await page.reload();
  await expect(page.getByRole("combobox", { name: "Language" })).toHaveText(
    /Another language/,
  );
  await expect(page.getByLabel("Language tag")).toHaveValue("fr-CA");
  await expect(page.getByRole("radio", { name: "Short" })).toHaveAttribute(
    "aria-checked",
    "true",
  );
  await expect(page.getByLabel("Style note")).toHaveValue(
    "Use our product names.",
  );
  await expect(
    page.getByRole("switch", { name: "Compact answer cards for agents" }),
  ).toBeChecked();

  // Back to the question's own language, by name from the list.
  await page.getByRole("combobox", { name: "Language" }).click();
  await page.getByRole("option", { name: "Same as the question" }).click();
  await expect(page.getByLabel("Language tag")).toHaveCount(0);
  await save.click();
  await expect(save).toBeDisabled();
});

test("a member reads how answers read, and can't change it", async ({
  page,
}) => {
  await signIn(page);
  await page.goto("/settings/threads");
  await page.getByRole("combobox", { name: "Language" }).click();
  await page.getByRole("option", { name: "Japanese" }).click();
  await page.getByRole("radio", { name: "Detailed" }).click();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Answer settings saved")).toBeVisible();

  await page.context().clearCookies();
  await signIn(page, "alan@example.com");
  await page.goto("/settings/threads");
  const panel = page.locator(".wk-settings");
  await expect(panel.getByText("Japanese (ja)")).toBeVisible();
  await expect(panel.getByText("Detailed", { exact: true })).toBeVisible();
  await expect(panel.getByText("In full")).toBeVisible();
  await expect(
    panel.getByText("Only owners and admins change these."),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Save" })).toHaveCount(0);
  await expect(page.getByLabel("Style note")).toHaveCount(0);
});
