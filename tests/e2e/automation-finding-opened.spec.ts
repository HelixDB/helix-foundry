import type { Page } from "@playwright/test";
import {
  choose,
  expect,
  loadContracts,
  mock,
  postToWfe,
  signIn,
  test,
} from "./support/mock";

const A = "/v1/workspaces/ws_acme/foundry/automations";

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

test("runs once when a decision opens, and not for what was open before", async ({
  page,
}) => {
  await mock.configure({ automationStepMs: 100 });
  await signIn(page);
  await loadContracts(page);
  const at = (y: number) => ({ x: 0, y });
  const made = (
    await postToWfe(page, A, {
      name: "New decisions",
      clientToken: "e2e-new-decisions",
      specJson: JSON.stringify({
        v: 1,
        nodes: [
          {
            id: "start",
            kind: "trigger",
            config: {
              kind: "finding_opened",
              ontology_id: "ont_acme_contracts",
              finding_kind: "decision",
            },
            position: at(0),
          },
          {
            id: "email",
            kind: "notify",
            config: { message: "New decisions opened" },
            position: at(150),
          },
        ],
        edges: [{ from: "start", to: "email" }],
      }),
    })
  ).automation;
  await postToWfe(page, `${A}/${made.id}:approve`, {
    expectedRevision: made.revision,
  });
  // The leads and insights already open are not decisions: no run.
  await page.goto(`/workflows/${made.id}?tab=runs`);
  await expect(page.getByText("No runs yet")).toBeVisible();
  // The next load brings a decision.
  await mock.configure({ findingsShift: true });
  await page.goto(`/workflows/${made.id}?tab=runs`);
  await expect(
    page
      .getByRole("list", { name: "Runs" })
      .getByRole("link", { name: /A finding opened in “Customer contracts”/ }),
  ).toHaveCount(1, { timeout: 20_000 });
});
