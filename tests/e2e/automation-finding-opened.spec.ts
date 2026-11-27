import type { Page } from "@playwright/test";
import { choose, expect, signIn, test } from "./support/mock";

// The finding_opened trigger in the workflow editor: its template, "Email me
// when new decisions open", and the picker's kind-of-finding filter.

const inspector = (page: Page) =>
  page.getByRole("complementary", { name: "Inspector" });
const canvas = (page: Page) =>
  page.getByRole("region", { name: "Steps on a canvas" });

test("drafts the decisions digest and narrows it to a kind of finding", async ({
  page,
}) => {
  await signIn(page);
  await page.goto(
    "/workflows/new?template=decisions-digest&ontology=ont_acme_contracts",
  );
  const drafted = inspector(page).getByRole("list", { name: "Steps" });
  await expect(drafted).toContainText(
    "a decision opens in “Customer contracts”",
  );
  await canvas(page)
    .locator(".react-flow__node")
    .filter({ hasText: "decision opens" })
    .click();
  await expect(
    inspector(page).getByRole("combobox", { name: "Kind of finding" }),
  ).toContainText("Decisions");
  await choose(
    inspector(page).getByRole("combobox", { name: "Kind of finding" }),
    "Leads",
  );
  await inspector(page)
    .getByRole("button", { name: "Back to the summary" })
    .click();
  await expect(drafted).toContainText("a lead opens in “Customer contracts”");
});

test("the trigger picker offers findings", async ({ page }) => {
  await signIn(page);
  await page.goto("/workflows/new?template=blank");
  await canvas(page).locator(".react-flow__node").first().click();
  await page
    .getByRole("combobox", { name: /trigger|starts/i })
    .first()
    .click();
  await expect(
    page.getByRole("option", { name: "When a finding opens in an ontology" }),
  ).toBeVisible();
});
