import type { Browser, Page } from "@playwright/test";
import { expect, loadContracts, mock, signIn, test } from "./support/mock";

// Decisions for a grantee (a member restricted to what source grants give):
// the section is theirs, read only. Reaching the whole load, they see what
// an owner sees, flips included; reaching part of it, they see only the
// findings whose reads are whole for them, and fewer flips, never others.
// Eve is a member of Acme restricted to the General set; an owner shares
// Stripe with her, which holds part of Customer contracts.

const O = "/decisions/ont_acme_contracts";
const main = (page: Page) => page.getByRole("main");
const row = (page: Page, name: RegExp | string) =>
  main(page).getByRole("link", { name });

async function shareWithEve(page: Page) {
  await page.goto("/settings/access?tab=people");
  await page.getByRole("button", { name: "Sources for Eve Adler" }).click();
  const sources = page.getByRole("dialog", { name: "Sources for Eve Adler" });
  await sources.getByRole("checkbox", { name: /^Stripe/ }).check();
  await sources.getByRole("button", { name: "Save" }).click();
  await expect(page.getByText("Saved what Eve Adler can read.")).toBeVisible();
}

async function asEve(browser: Browser) {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const page = await context.newPage();
  await signIn(page, "eve@example.com");
  return page;
}

test("a grantee who reaches the whole load reads every finding with its flips, and decides nothing", async ({
  page,
  browser,
}) => {
  await signIn(page);
  await loadContracts(page);
  await shareWithEve(page);
  await mock.configure({ findingsShift: true, findingsGrantee: "full" });

  const eve = await asEve(browser);
  await eve.goto("/decisions");
  await expect(eve).toHaveURL(new RegExp(`${O}$`));
  // Decisions is in her sidebar.
  await expect(
    eve.getByRole("link", { name: "Decisions", exact: true }).first(),
  ).toBeVisible();
  await row(eve, /65 before, 90 now/).click();
  const flips = main(eve).getByRole("region", { name: "What would flip it" });
  await expect(flips.locator("[data-flip]")).toHaveCount(2);
  // She reads and decides nothing: no Accept, Dismiss or Acknowledge.
  for (const name of [/^Accept:/, "Dismiss", "Acknowledge", "Restore"])
    await expect(main(eve).getByRole("button", { name })).toHaveCount(0);
  await expect(
    main(eve).getByText("An owner or admin decides what to do with a finding."),
  ).toBeVisible();
  // The run's counts are the owner's: she reads the outcome only.
  await eve.goto(`${O}?tab=leads`);
  await expect(row(eve, /Jessop & Lane Interiors/)).toBeVisible();
  await eve.context().close();
});

test("a grantee who reaches part of the load reads only the findings whole for her, a lead hidden for a funding source she lacks", async ({
  page,
  browser,
}) => {
  await signIn(page);
  await loadContracts(page);
  await shareWithEve(page);
  await mock.configure({ findingsShift: true, findingsGrantee: "partial" });

  const names = (p: Page) => main(p).locator(".dd-row-subject").allInnerTexts();
  await page.goto(`${O}?tab=leads`);
  await expect(row(page, /Merriweather Pharmacy/)).toBeVisible();
  const owners = await names(page);

  // She sees leads only when every read they rest on is whole for her: fewer
  // than the owner, none the owner doesn't.
  const eve = await asEve(browser);
  await eve.goto(`${O}?tab=leads`);
  await expect(main(eve).locator(".dd-row, .hf-empty").first()).toBeVisible();
  const hers = await names(eve);
  expect(hers.length).toBeLessThan(owners.length);
  for (const n of hers) expect(owners).toContain(n);

  // A decision whose reads aren't whole for her is hidden; one that is shows
  // fewer flips than the owner's two, never other ones.
  await eve.goto(O);
  await expect(main(eve).locator(".dd-row, .hf-empty").first()).toBeVisible();
  const decision = row(eve, /65 before, 90 now/);
  if (await decision.count()) {
    await decision.click();
    const flips = main(eve).getByRole("region", {
      name: "What would flip it",
    });
    expect(await flips.locator("[data-flip]").count()).toBeLessThan(2);
  }
  await eve.context().close();
});
