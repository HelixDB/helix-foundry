import { expect, test as base, type Page } from "@playwright/test";
import { e2eLocalPorts } from "../../../mock/env";
import { choose, uploadAndLoadContract } from "../support/mock";

// A local build with no AI provider: a hunt is built by hand, counted as it
// grows, and confirmed; drafting from words is not offered, and the page
// says why. Insights, changes and leads need no AI.

const MOCK = `http://127.0.0.1:${e2eLocalPorts.mock}`;
const configure = (config: Record<string, unknown>) =>
  fetch(`${MOCK}/__mock/config`, {
    method: "POST",
    body: JSON.stringify(config),
  });

const test = base.extend<{ fresh: void }>({
  fresh: [
    // Playwright fixtures must destructure their first argument.
    // eslint-disable-next-line no-empty-pattern
    async ({}, use) => {
      await fetch(`${MOCK}/__mock/reset`, { method: "POST" });
      await use();
    },
    { auto: true },
  ],
});

const goals = (page: Page) => page.getByRole("region", { name: "Goals" });

test("builds a hunt by hand with no AI provider", async ({ page }) => {
  await configure({ loadStepMs: 200 });
  await uploadAndLoadContract(page);
  // The install's provider goes after the load (uploads need one).
  await configure({ aiDefault: false, findingsAgent: false });
  await page.goto("/ontology/ont_acme_contracts");
  await goals(page).getByRole("button", { name: "New goal" }).click();
  const d = page.getByRole("dialog", { name: "New goal" });
  await d
    .getByLabel("What are you looking for?")
    .fill("Customers whose contracts ended");
  // Drafting is not offered; the builder is already open.
  await expect(d.getByRole("button", { name: "Draft criteria" })).toHaveCount(
    0,
  );
  await expect(d.getByText("Drafting from your words needs")).toBeVisible();
  await choose(d.getByRole("combobox", { name: "Looking for" }), "Customer");
  const match = d.getByRole("group", { name: "Match 1" });
  const anchor = d.getByRole("group", { name: "Passed on" });
  await choose(
    anchor.getByRole("combobox", { name: "Follow a link" }),
    "← signed_with Contract",
  );
  await choose(
    anchor.getByRole("combobox", { name: "Date column" }),
    "Contract.signed_on",
  );
  await expect(match.locator(".dg-count")).toContainText(/\d+ customers?/);
  await expect(anchor.locator(".dg-count")).toContainText(/\d+ customers?/);
  await d.getByRole("button", { name: "Confirm criteria" }).click();
  await expect(d).toBeHidden();
  await expect(goals(page)).toContainText("Customers whose contracts ended");
});
