import type { Page } from "@playwright/test";
import {
  expect,
  file,
  loadVersion3,
  makeContractsCurrent,
  mock,
  signIn,
  test,
  uploadInData,
} from "./support/mock";

// A property value the checker wasn't sure of, which a load holds back: a
// person approves the value read, enters another, or rejects it, on the
// document's page and in the review walk.

const O = "/ontology/ont_acme_contracts",
  X = "/explore/ont_acme_contracts";
const UNSURE =
  "# Unsure deal\n\nGlobex Corporation signed. The Agreement runs for about 36 months.\n";
const contract = `${X}/entities/${Buffer.from("Contract\0n:unsure deal").toString("base64url")}`;

async function setup(page: Page) {
  await mock.configure({ loadStepMs: 200 });
  await signIn(page);
  await makeContractsCurrent(page);
  await uploadInData(page, [file("unsure.md", UNSURE)]);
  await loadVersion3(page);
}
const card = (page: Page) => page.getByRole("article");
const heading = (page: Page) => card(page).getByRole("heading", { level: 2 });

test("approves a held value on its document's page, and takes it back", async ({
  page,
}) => {
  await setup(page);
  await page.goto(`${O}/connections`);
  await page
    .getByRole("grid", { name: "Documents" })
    .getByRole("link", { name: "unsure.md", exact: true })
    .click();
  const tab = page.getByRole("tab", { name: /^Needs review/ });
  await expect(tab).toContainText("1");
  await tab.click();
  const card = page
    .getByRole("list", { name: "Needs review" })
    .getByRole("listitem")
    .filter({ hasText: "Approving sets term_months" })
    .last();
  await expect(card).toContainText(
    "Approving sets term_months of Unsure deal to 36.",
  );
  const sent = page.waitForRequest((r) =>
    /\/reviews\/[^/]+:settle$/.test(r.url()),
  );
  await card.getByRole("button", { name: "Approve", exact: true }).click();
  expect((await sent).postDataJSON()).toEqual({
    decision: { prop: { integer: "36" } },
  });
  // Settled: the card says so, and the tab asks for nothing more.
  await expect(
    page.getByText(/^Decided: 36\. This load holds it\./),
  ).toBeVisible();
  await expect(tab).not.toContainText("1");
  await page
    .getByRole("list", { name: "Saved decisions" })
    .getByRole("button", { name: "Remove decision" })
    .click();
  await expect(tab).toContainText("1");
  // The entity's page asks for it again, and holds no value of it.
  await page.goto(contract);
  await expect(page.getByRole("tab", { name: /^Needs review/ })).toContainText(
    "1",
  );
  await expect(page.getByText("36", { exact: true })).toHaveCount(0);
});

test("walks a held value: another value entered in its place, and undone", async ({
  page,
}) => {
  await setup(page);
  await page.goto(`${O}/review?kind=value`);
  await expect(heading(page)).toHaveText(
    "Is 36 the term_months of Unsure deal?",
  );
  await expect(
    page.getByText("Needs you: the checker wasn’t sure of this value", {
      exact: false,
    }),
  ).toBeVisible();
  const field = page.getByLabel("Or enter the right value");
  const enter = page.getByRole("button", { name: "Use this value" });
  // Keys typed in the field are no commands, and what the property doesn't
  // take is never sent.
  await field.fill("two years");
  await enter.click();
  await expect(
    page.getByText("That isn’t a value it takes. A whole number."),
  ).toBeVisible();
  await field.fill("24");
  const sent = page.waitForRequest((r) => /reviews:batchSettle$/.test(r.url()));
  await enter.click();
  expect((await sent).postDataJSON()).toMatchObject({
    items: [{ decision: { prop: { integer: "24" } } }],
    expectOpen: true,
  });
  // Undone, the card is back; entered again, it stays settled.
  await expect(
    page.getByRole("heading", { level: 2, name: "All caught up" }),
  ).toBeVisible();
  await page.keyboard.press("z");
  await expect(heading(page)).toHaveText(
    "Is 36 the term_months of Unsure deal?",
  );
  await field.fill("24");
  const saved = page.waitForResponse((r) =>
    /reviews:batchSettle$/.test(r.url()),
  );
  await enter.click();
  await saved;
  await page.goto(contract);
  await expect(page.locator(".ex-props")).toContainText(/term_months\s*24/);
  await page.goto(`${O}/review?kind=value`);
  await expect(page.getByRole("tab", { name: /^Facts/ })).toBeVisible();
  await expect(
    page.getByText("Is 36 the term_months of Unsure deal?"),
  ).toHaveCount(0);
});

test("rejects a held value on its document's page and in the walk, and lists it again", async ({
  page,
}) => {
  await setup(page);
  await page.goto(`${O}/connections`);
  await page
    .getByRole("grid", { name: "Documents" })
    .getByRole("link", { name: "unsure.md", exact: true })
    .click();
  const tab = page.getByRole("tab", { name: /^Needs review/ });
  await expect(tab).toContainText("1");
  await tab.click();
  const sent = page.waitForRequest((r) =>
    /\/reviews\/[^/]+:settle$/.test(r.url()),
  );
  await page
    .getByRole("list", { name: "Needs review" })
    .getByRole("button", { name: "Reject", exact: true })
    .click();
  expect((await sent).postDataJSON()).toEqual({
    decision: {
      reject: { statementHash: expect.stringMatching(/^[0-9a-f]{64}$/) },
    },
  });
  // It leaves the page, but for its saved decision, which lists it again.
  await expect(tab).not.toContainText("1");
  await expect(page.getByText("Approving sets term_months")).toHaveCount(0);
  const saved = page.getByRole("list", { name: "Saved decisions" });
  await expect(saved).toContainText("Rejected: “");
  await saved.getByRole("button", { name: "Remove decision" }).click();
  await expect(tab).toContainText("1");
  await expect(
    page.getByText("Decision removed. The review is listed again."),
  ).toBeVisible();
  // The walk: X rejects it, and Undo takes that back.
  await page.goto(`${O}/review?kind=value`);
  await expect(heading(page)).toHaveText(
    "Is 36 the term_months of Unsure deal?",
  );
  const batch = page.waitForRequest((r) =>
    /reviews:batchSettle$/.test(r.url()),
  );
  await page.keyboard.press("x");
  expect((await batch).postDataJSON()).toMatchObject({
    items: [{ decision: { reject: {} } }],
    expectOpen: true,
  });
  await expect(
    page.getByRole("heading", { level: 2, name: "All caught up" }),
  ).toBeVisible();
  await page.keyboard.press("z");
  await expect(heading(page)).toHaveText(
    "Is 36 the term_months of Unsure deal?",
  );
  const again = page.waitForResponse((r) =>
    /reviews:batchSettle$/.test(r.url()),
  );
  await card(page).getByRole("button", { name: "Reject" }).click();
  await again;
  await page.goto(`${O}/review?kind=value`);
  await expect(page.getByRole("tab", { name: /^Facts/ })).toBeVisible();
  await expect(
    page.getByText("Is 36 the term_months of Unsure deal?"),
  ).toHaveCount(0);
  // Nothing was written.
  await page.goto(contract);
  await expect(
    page.getByRole("heading", { level: 1, name: /Unsure deal/i }),
  ).toBeVisible();
  await expect(page.getByText("36", { exact: true })).toHaveCount(0);
});
