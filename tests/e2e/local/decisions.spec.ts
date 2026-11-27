import { expect, test as base, type Page } from "@playwright/test";
import { e2eLocalPorts } from "../../../mock/env";
import { uploadAndLoadContract } from "../support/mock";

// Decisions on a local build against its mock: with no AI provider, or one
// that can't take several calls at once, the insights and leads still
// appear and say what the model's part left out.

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
const main = (page: Page) => page.getByRole("main");

test("with no AI provider the insights appear, and the model's part says it was left out", async ({
  page,
}) => {
  await configure({ findingsAgent: false, loadStepMs: 100 });
  await uploadAndLoadContract(page);
  await page.goto("/decisions/ont_acme_contracts?tab=health");
  await expect(
    main(page).getByRole("link", { name: /40 Invoices break/ }),
  ).toBeVisible();
  await expect(
    main(page).getByText(
      /^Decisions need an AI provider that takes several calls at once; insights still appear\./,
    ),
  ).toBeVisible();
  await expect(
    main(page).getByText("No AI provider is set up for this workspace."),
  ).toBeVisible();
  // The model's finding isn't among them.
  await expect(main(page).getByText("Written by the model")).toHaveCount(0);
});

test("an AI server that takes too few calls at once is named, and insights still appear", async ({
  page,
}) => {
  await configure({ findingsAgent: "excluded", loadStepMs: 100 });
  await uploadAndLoadContract(page);
  await page.goto("/decisions/ont_acme_contracts?tab=health");
  await expect(
    main(page).getByRole("link", { name: /40 Invoices break/ }),
  ).toBeVisible();
  await expect(
    main(page).getByText(
      /^Decisions need an AI provider that takes several calls at once; insights still appear\. The workspace's model server takes fewer than three calls at once\./,
    ),
  ).toBeVisible();
});

test("a local install reads its leads as the one owner, with no grantee's notes", async ({
  page,
}) => {
  await configure({ loadStepMs: 100 });
  await uploadAndLoadContract(page);
  await page.goto("/decisions/ont_acme_contracts?tab=leads");
  await expect(
    main(page).getByRole("link", { name: /Easton Marine Supplies/ }),
  ).toBeVisible();
  await expect(main(page).getByText("Not shared with you")).toHaveCount(0);
});
