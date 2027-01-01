import type { Browser, Locator, Page } from "@playwright/test";
import { textPdf } from "../../mock/pdf-text";
import {
  expect,
  file,
  mock,
  signIn,
  test,
  uploadAndLoadContract,
  uploadInData,
} from "./support/mock";

// A workspace that has used the AI its plan includes (mock/allowance.ts): a
// banner says so on every page until Later, and whatever asks for AI work is
// refused in the same words, with what the reader can do about it. Its own
// model key, or a bigger plan, lets it go on. Work that needs no model goes
// on meanwhile, and everything still reads.

const O = "/ontology/ont_acme_contracts";
const STOPPED =
  "This workspace has used its AI for this period, so questions, Founder, loads, drafts and agents have stopped.";
const RESETS = /It resets on \d{1,2} [A-Z][a-z]+\./;
const usedUp = () => mock.configure({ aiUsedPermille: 1000 });
const banner = (page: Page) =>
  page.getByRole("region", { name: "This workspace’s AI is used up" });
/** A refusal in place, where the work was asked for. */
const refusal = (within: Page | Locator) =>
  within.getByRole("alert").filter({ hasText: STOPPED });
/** What `at` offers to do about it, in order. */
const offered = (at: Locator) => at.getByRole("link").allInnerTexts();

async function as(browser: Browser, email: string) {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const page = await context.newPage();
  await signIn(page, email);
  return page;
}
const composer = (page: Page) =>
  page.getByRole("main").getByRole("form", { name: "Message Founder" });
async function tell(page: Page, text: string) {
  await composer(page).getByRole("textbox", { name: "Message" }).fill(text);
  await composer(page)
    .getByRole("button", { name: "Send", exact: true })
    .click();
}

test("the banner says what stopped, when it resets and what each person can do, until Later", async ({
  page,
  browser,
}) => {
  await mock.configure({ aiUsedPermille: 999 });
  await signIn(page);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  // Nothing is said before it is all used.
  await expect(banner(page)).toHaveCount(0);

  await usedUp();
  await page.goto("/data");
  await expect(banner(page)).toContainText(STOPPED);
  await expect(banner(page)).toContainText(RESETS);
  await expect(banner(page)).toContainText(
    "To go on now, upgrade to Max or add your own model key.",
  );
  await expect(banner(page)).not.toContainText("$");
  expect(await offered(banner(page))).toEqual([
    "Upgrade",
    "Add your own key",
    "See usage",
  ]);

  const member = await as(browser, "alan@example.com");
  await expect(banner(member)).toContainText(
    "An owner can upgrade to Max or add a model key.",
  );
  // The words say who can: nothing here is theirs to do.
  expect(await offered(banner(member))).toEqual([]);
  await mock.configure({ alanRole: "WORKSPACE_ROLE_ADMIN" });
  await member.reload();
  await expect(banner(member)).toContainText(
    "To go on now, upgrade to Max or ask an owner to add a model key.",
  );
  expect(await offered(banner(member))).toEqual(["Upgrade", "See usage"]);

  // Later hides it for the period, on every page and across a reload.
  await banner(page).getByRole("button", { name: "Later" }).click();
  await expect(banner(page)).toHaveCount(0);
  await page.goto("/dashboards");
  await expect(
    page.getByRole("heading", { level: 1, name: "Dashboards" }),
  ).toBeVisible();
  await expect(banner(page)).toHaveCount(0);
  // The next period's is another.
  await mock.configure({
    foundryPlans: { ws_acme: { trial: { endsInDays: 3 } } },
  });
  await page.reload();
  await expect(banner(page)).toContainText(
    "This workspace has used the AI in its trial. To go on now, subscribe or add your own model key.",
  );
  await expect(banner(page)).not.toContainText("resets");
  await banner(page).getByRole("link", { name: "Choose a plan" }).click();
  await expect(page).toHaveURL(/\/settings\/billing$/);
});

test("a question, a message, a draft, a load and a scan's reading are refused where they are asked", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 100 });
  await signIn(page);
  await uploadAndLoadContract(page);
  await uploadInData(page, [file("scan.pdf", textPdf([[], []]))]);
  const requests = (await mock.stats()).requests.length;
  await usedUp();

  // Founder: what was typed goes back in the box.
  await page.goto("/ask/ont_acme_contracts");
  await banner(page).getByRole("button", { name: "Later" }).click();
  await tell(page, "Who signed the services agreement?");
  const said = refusal(page.getByRole("main"));
  await expect(said).toContainText(RESETS);
  await expect(
    composer(page).getByRole("textbox", { name: "Message" }),
  ).toHaveValue("Who signed the services agreement?");
  await expect(said.getByRole("link", { name: "Upgrade" })).toHaveAttribute(
    "href",
    "/settings/billing",
  );
  await expect(
    said.getByRole("link", { name: "Add your own key" }),
  ).toHaveAttribute("href", "/settings/ai");
  await expect(said.getByRole("link", { name: "See usage" })).toHaveAttribute(
    "href",
    "/settings/usage",
  );

  await page.goto(`${O}/generate`);
  await page.getByLabel("Goal").fill("Billing health");
  await page.getByRole("button", { name: "Generate", exact: true }).click();
  await expect(refusal(page.getByRole("main"))).toContainText(RESETS);
  await expect(page).toHaveURL(/\/generate$/);

  await page.goto(`${O}?new-load=1`);
  const dialog = page.getByRole("dialog", { name: /^Load version 3 into/ });
  await expect(dialog).toContainText("Reading documents uses your plan’s AI.");
  await dialog.getByRole("button", { name: "Load", exact: true }).click();
  await expect(refusal(dialog)).toContainText(RESETS);

  await page.goto("/data/documents");
  await page
    .getByRole("link", { name: /scan\.pdf/ })
    .first()
    .click();
  await expect(page.getByRole("main")).toContainText(
    /reads its 2 pages as pictures, which uses your plan’s AI\./,
  );
  await page.getByRole("button", { name: "Read with AI" }).click();
  // It sits in the scan's own alert.
  await expect(refusal(page.getByRole("main")).last()).toContainText(RESETS);

  // Each was asked once, and refused.
  const asked = (await mock.stats()).requests
    .slice(requests)
    .filter((r) =>
      /^POST .*(\/turns|:generate|\/loads|:deep-read) \d+$/.test(r),
    );
  expect(asked.map((r) => r.replace(/^.*[:/]/, ""))).toEqual([
    "turns 400",
    "generate 400",
    "loads 400",
    "deep-read 400",
  ]);
});

test("a restricted member reads only that questions are paused, and until when", async ({
  page,
  browser,
}) => {
  await mock.configure({ loadStepMs: 100 });
  await signIn(page);
  await uploadAndLoadContract(page);
  const eve = await as(browser, "eve@example.com");
  await expect(composer(eve)).toBeVisible();
  await usedUp();
  await eve.reload();
  await tell(eve, "Who signed the services agreement?");
  const said = eve
    .getByRole("main")
    .getByRole("alert")
    .filter({ hasText: "Questions are paused here until" });
  await expect(said).toHaveText(
    /^Questions are paused here until \d{1,2} [A-Z][a-z]+\.$/,
  );
  expect(await offered(said)).toEqual([]);
  // Not how much the workspace used, nor what it might buy.
  await expect(banner(eve)).toHaveCount(0);
  await expect(eve.locator("body")).not.toContainText(/used its AI|upgrade/i);
});

test("a refusal brings the banner, and a bigger plan lets the work go on", async ({
  page,
}) => {
  await mock.configure({ agentStepMs: 50, checkoutCardOnFile: true });
  await signIn(page);
  await page.goto("/ask/ont_acme_contracts");
  await expect(composer(page)).toBeVisible();
  // It runs out while the page is open.
  await usedUp();
  await expect(banner(page)).toHaveCount(0);
  await tell(page, "What can you do?");
  await expect(refusal(page.getByRole("main"))).toBeVisible();
  await expect(banner(page)).toBeVisible();

  await banner(page).getByRole("link", { name: "Upgrade" }).click();
  await page.getByRole("button", { name: "Switch to Max" }).click();
  await page
    .getByRole("dialog", { name: "Switch to Foundry Max?" })
    .getByRole("button", { name: "Switch to Max" })
    .click();
  await expect(
    page.getByRole("heading", { name: /Foundry Max/ }),
  ).toContainText("Active");
  await expect(banner(page)).toHaveCount(0);
  await page.goto("/ask/ont_acme_contracts");
  await tell(page, "What can you do?");
  await expect(
    page.getByRole("main").getByRole("log", { name: "Conversation" }),
  ).toContainText("What can you do?");
  await expect(refusal(page.getByRole("main"))).toHaveCount(0);
});

test("on Max the one thing left is the workspace's own key, which takes the banner away", async ({
  page,
}) => {
  await mock.configure({ checkoutCardOnFile: true, aiProbeMs: 50 });
  await signIn(page);
  await page.goto("/settings/billing");
  await page.getByRole("button", { name: "Switch to Max" }).click();
  await page
    .getByRole("dialog", { name: "Switch to Foundry Max?" })
    .getByRole("button", { name: "Switch to Max" })
    .click();
  await expect(
    page.getByRole("heading", { name: /Foundry Max/ }),
  ).toContainText("Active");
  await usedUp();
  await page.goto("/settings/ai");
  await expect(banner(page)).toContainText(
    "To go on now, add your own model key.",
  );
  expect(await offered(banner(page))).toEqual([
    "Add your own key",
    "See usage",
  ]);

  await page
    .getByRole("group", { name: "Where AI runs" })
    .getByRole("radio", { name: "Claude", exact: true })
    .check();
  await page.getByLabel("API key").fill("sk-ant-api03-own-key-1234567890");
  await page.getByRole("button", { name: "Test and save" }).click();
  await page
    .getByRole("dialog", { name: "Change where AI runs?" })
    .getByRole("button", { name: "Test and save" })
    .click();
  await expect(banner(page)).toHaveCount(0, { timeout: 15_000 });
  await page.goto("/settings/usage");
  await expect(banner(page)).toHaveCount(0);
});
