import type { Page } from "@playwright/test";
import {
  expect,
  file,
  finishOntology,
  mock,
  signIn,
  test,
  uploadCard,
} from "./support/mock";
import { MOCK_SETUP, MOCK_SETUP_TOKEN } from "../../mock/prepared-setups";

// A setup Helix prepared for a company: its page (/for/<token>), read before
// signing in, and the wizard it opens with the company and goal filled in,
// on what to connect first.

const LINK = `/for/${MOCK_SETUP_TOKEN}`,
  DRAFT = /\/foundry\/company-research\/[^/]+:draft-goal$/;

const connectFirst = (page: Page) =>
  page.getByRole("list", { name: "Connect first" });
/** From the page's button, signed in as someone new in a new workspace. */
async function setUp(page: Page) {
  await page.goto(LINK);
  await page.getByRole("link", { name: "Set it up" }).click();
  await page.waitForURL(/\/login\?return_to=/);
  await signIn(page, "grace@example.com");
  await page.getByRole("button", { name: "Create workspace" }).click();
  const create = page.getByRole("dialog", { name: "Create a workspace" });
  await create.getByLabel("Workspace name").fill("Globex");
  await create.getByRole("button", { name: "Create workspace" }).click();
  await expect(connectFirst(page)).toBeVisible();
}

test("shows a prepared setup to anyone with its link, and sends its address nowhere", async ({
  page,
}) => {
  const res = await page.goto(LINK);
  expect(res!.headers()).toMatchObject({
    "referrer-policy": "no-referrer",
    "x-robots-tag": "noindex, nofollow",
  });
  await expect(page).toHaveTitle("Globex on Helix Foundry");
  await expect(
    page.getByRole("heading", { level: 1, name: MOCK_SETUP.lead }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("region", { name: "Questions it would answer" })
      .getByRole("listitem"),
  ).toHaveCount(3);
  const sources = page
    .getByRole("region", { name: "What to connect first" })
    .getByRole("listitem");
  await expect(sources).toHaveText([
    /PostgreSQL.*Orders, parts and shipments/,
    /Salesforce/,
    /Documents.*Contracts with penalty clauses/,
  ]);
  // What Helix assumed is folded, and says whose words it is.
  const assumed = page.getByText("What we assumed about Globex");
  await expect(page.getByText(MOCK_SETUP.summary)).toBeHidden();
  await assumed.click();
  await expect(page.getByText(MOCK_SETUP.summary)).toBeVisible();
  await expect(
    page.getByText(/Written by Helix from public information, not by Globex\./),
  ).toBeVisible();
});

test("says so when nothing is at the link", async ({ page }) => {
  await page.goto("/for/globex-aaaaaaaaaaaaaaaaaaaa");
  await expect(page.getByText("There’s nothing at this link")).toBeVisible();
  await expect(page.getByRole("link", { name: "Set it up" })).toHaveCount(0);
  await signIn(page, "ada@example.com");
  await page.goto("/ontology/new?setup=globex-aaaaaaaaaaaaaaaaaaaa");
  await expect(
    page.getByText(/setup this link names was deleted/),
  ).toBeVisible();
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await expect(page.getByLabel("Company website")).toBeVisible();
});

test("opens the wizard filled in, on what to connect first, through sign-in and a new workspace", async ({
  page,
}) => {
  await setUp(page);
  await expect(page).toHaveURL(/\/ontology\/new\?step=sources$/);
  // The company is done; the step's own pickers are folded away.
  await expect(
    page.getByRole("button", { name: "Edit Your company" }),
  ).toBeVisible();
  await expect(page.getByText("No connectors yet")).toBeHidden();
  const rows = connectFirst(page).getByRole("listitem");
  await expect(rows).toHaveCount(3);
  // A connector's button opens its own form.
  await rows.nth(1).getByRole("button", { name: "Connect Salesforce" }).click();
  const dialog = page.getByRole("dialog", { name: "Salesforce" });
  await expect(dialog.getByLabel(/My Domain URL/)).toBeVisible();
  await dialog.getByRole("button", { name: "Close" }).click();
  // Documents upload in place, are chosen, and the step goes on.
  const chooser = page.waitForEvent("filechooser");
  await rows.nth(2).getByRole("button", { name: "Upload documents" }).click();
  await (await chooser).setFiles(file("contract.md", "# Penalty\n\nNone."));
  await expect(uploadCard(page, "contract.md")).toBeVisible();
  await expect(rows.nth(2)).toContainText("1 chosen");
  await page.getByRole("button", { name: "Continue" }).click();
  // The goal is the setup's, written by no model call.
  await expect(page.getByRole("textbox", { name: /goal/i })).toHaveValue(
    MOCK_SETUP.goal,
  );
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(
    page.getByText("Foundry creates Globex operations"),
  ).toBeVisible();
  expect(
    (await mock.stats()).requests.filter((r) => r.includes("company-research")),
  ).toEqual([]);
  await finishOntology(page);
});

/** Corrects when an order is late, and presses Write the goal. */
async function correctAnswer(page: Page) {
  await page.getByRole("button", { name: "Edit Your company" }).click();
  const right = page.getByRole("button", { name: "This looks right to me" });
  await expect(page.getByText(MOCK_SETUP.summary)).toBeVisible();
  await right.click();
  await expect(page.getByText("2 of 3")).toBeVisible();
  await right.click();
  await page.getByRole("button", { name: "Change it" }).click();
  await page
    .getByRole("textbox", { name: "When does an order count as late?" })
    .fill("A week after its promised date");
  await page.getByRole("button", { name: "Write the goal" }).click();
}
const draft = (page: Page) =>
  page.waitForRequest(
    (r) => r.method() === "POST" && DRAFT.test(new URL(r.url()).pathname),
  );
const upload = async (page: Page) => {
  const chooser = page.waitForEvent("filechooser");
  await connectFirst(page)
    .getByRole("button", { name: "Upload documents" })
    .click();
  await (await chooser).setFiles(file("contract.md", "# Penalty\n\nNone."));
  await expect(connectFirst(page)).toContainText("1 chosen");
};

test("writes the goal again from an answer the company corrected", async ({
  page,
}) => {
  await setUp(page);
  const drafted = draft(page);
  await correctAnswer(page);
  // Real research in this workspace, then a draft that reads the answers.
  const body = (await drafted).postDataJSON() as Record<string, unknown>;
  expect(body).toMatchObject({ answers: [], summary: MOCK_SETUP.summary });
  expect(body.data).toContain("A week after its promised date");
  await expect(connectFirst(page)).toBeVisible();
});

test("writes it on the goal step when the page was left before the draft landed, and once", async ({
  page,
}) => {
  await setUp(page);
  await upload(page);
  await mock.configure({ companyResearchMs: 20_000 });
  await correctAnswer(page);
  await expect(connectFirst(page)).toBeVisible();
  await page.reload();
  await mock.configure({ companyResearchMs: 50 });
  await expect(connectFirst(page)).toBeVisible();
  const drafted = draft(page);
  await page.getByRole("button", { name: "Continue" }).click();
  expect((await drafted).postData()).toContain("A week after");
  const goal = page.getByRole("textbox", { name: /goal/i });
  await expect(goal).not.toHaveValue(MOCK_SETUP.goal);
  await expect(goal).not.toHaveValue("");
  // Written: a refresh keeps it, and writes nothing again.
  const written = await goal.inputValue();
  const drafts = async () =>
    (await mock.stats()).requests.filter((r) => r.includes(":draft-goal"))
      .length;
  const before = await drafts();
  await page.reload();
  await expect(goal).toHaveValue(written);
  expect(await drafts()).toBe(before);
});

test("offers the documents a workspace already has, and chooses them only when asked", async ({
  page,
}) => {
  await setUp(page);
  await upload(page);
  // The link again starts over, with the documents still there.
  await page.goto(`/ontology/new?setup=${MOCK_SETUP_TOKEN}`);
  const rows = connectFirst(page);
  await expect(rows).toBeVisible();
  await expect(rows).not.toContainText("chosen");
  await expect(page.getByRole("button", { name: "Continue" })).toBeDisabled();
  await rows.getByRole("button", { name: "Use 1 uploaded document" }).click();
  await expect(rows).toContainText("1 chosen");
  await expect(page.getByRole("button", { name: "Continue" })).toBeEnabled();
});

test("opens the pickers when a first sync failed, which only they can retry", async ({
  page,
}) => {
  await page.route(/\/foundry\/connectors$/, (route) =>
    route.fulfill({
      json: {
        connectors: [
          {
            id: "conn_1",
            kind: "postgres",
            name: "Orders",
            config: { postgres: { host: "db.example.com" } },
            lastSync: {
              id: "sync_1",
              status: "CONNECTOR_SYNC_STATUS_FAILED",
              error: "permission denied for table orders",
            },
          },
        ],
      },
    }),
  );
  await setUp(page);
  await expect(connectFirst(page).getByRole("listitem").first()).toContainText(
    "Failed",
  );
  await expect(
    page.getByText("permission denied for table orders"),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Sync again" })).toBeVisible();
});
