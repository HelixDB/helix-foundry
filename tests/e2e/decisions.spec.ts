import type { Page } from "@playwright/test";
import { expect, loadContracts, mock, signIn, test } from "./support/mock";

// Decisions (/decisions, areas/decisions): what an ontology's findings runs
// published, as the mock seeds them for Customer contracts (mock/findings):
// the sidebar and tabs, a finding's words with value chips to their
// evidence, a re-check, a dismissal with its 5 s Undo, a shifted load's
// change and decision, accepting an option with what would flip it, and a
// finding the next run doesn't find again.

const O = "/decisions/ont_acme_contracts";
const main = (page: Page) => page.getByRole("main");
const tab = (page: Page, name: RegExp | string) =>
  page.getByRole("tab", { name });
const row = (page: Page, name: RegExp | string) =>
  main(page).getByRole("link", { name });
const sidebar = (page: Page) =>
  page.getByRole("navigation", { name: "Decisions" });

test("opens the loaded ontology's findings: a rule-breaks insight with numbers that open their evidence", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await page.goto("/decisions");
  await expect(page).toHaveURL(new RegExp(`${O}$`));
  // The tabs count what is open under each.
  await expect(tab(page, /^Decisions/)).toContainText("1");
  await expect(tab(page, /^Data health/)).toContainText("1");
  await expect(tab(page, /^Leads/)).toContainText("7");
  await expect(row(page, /64 Customers are invoiced/)).toBeVisible();

  await tab(page, /^Data health/).click();
  await expect(page).toHaveURL(/tab=health/);
  const insight = row(page, /65 Invoices break invoice_under_contract/);
  await expect(insight).toBeVisible();
  // The sidebar lists them by where they stand.
  await expect(
    sidebar(page).getByRole("heading", { name: "New" }),
  ).toBeVisible();
  await insight.click();

  // Its words, every number a chip to the read it comes from.
  const words = main(page).getByLabel("What it says");
  await expect(words).toContainText(
    "65 Invoices break invoice_under_contract, 100% of 65 Invoices.",
  );
  await expect(
    main(page).getByText("New", { exact: true }).first(),
  ).toBeVisible();
  await words.getByRole("button", { name: "100%: show its evidence" }).click();
  const breaks = main(page).locator("#dd-evidence-e1");
  await expect(breaks).toHaveClass(/is-focused/);
  await expect(breaks).toContainText("65");
  await expect(main(page).locator("#dd-evidence-e2")).toContainText("65");
  // Each read says when it was asked, and its query can be opened.
  await expect(breaks).toContainText(/Read on 20\d\d-\d\d-\d\d/);
  await expect(
    main(page).locator("#dd-evidence-e1").getByText("The query"),
  ).toBeVisible();
  await expect(
    main(page).getByRole("link", { name: "See the rule breaks" }),
  ).toBeVisible();
});

test("re-checks a finding, and dismisses it with a 5 s Undo, then restores it", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await page.goto(`${O}?tab=health`);
  await row(page, /65 Invoices break/).click();

  await main(page).getByRole("button", { name: "Re-check" }).click();
  await expect(main(page).getByText("Still holds")).toBeVisible();

  // Undo within the 5 seconds: nothing was sent.
  await main(page).getByRole("button", { name: "Dismiss" }).click();
  await expect(
    main(page).getByText("Dismissed", { exact: true }),
  ).toBeVisible();
  await main(page).getByRole("button", { name: "Undo" }).click();
  await expect(main(page).getByRole("button", { name: "Undo" })).toHaveCount(0);
  await expect(
    main(page).getByRole("button", { name: "Dismiss" }),
  ).toBeVisible();
  await page.reload();
  await expect(main(page).getByLabel("What it says")).toBeVisible();
  await expect(main(page).getByRole("button", { name: "Restore" })).toHaveCount(
    0,
  );

  // Left alone, it is sent once the 5 seconds pass.
  await main(page).getByRole("button", { name: "Dismiss" }).click();
  await expect(main(page).getByRole("button", { name: "Undo" })).toBeVisible();
  await expect(main(page).getByRole("button", { name: "Restore" })).toBeVisible(
    {
      timeout: 15_000,
    },
  );
  await expect(main(page).getByRole("button", { name: "Undo" })).toHaveCount(0);
  // It leaves the list unless the dismissed ones are shown.
  await page.goto(`${O}?tab=health`);
  await expect(row(page, /65 Invoices break/)).toHaveCount(0);
  await page.goto(`${O}?tab=health&dismissed=1`);
  await row(page, /65 Invoices break/).click();
  await main(page).getByRole("button", { name: "Restore" }).click();
  await expect(
    main(page).getByRole("button", { name: "Dismiss" }),
  ).toBeVisible();
  await expect(main(page).getByRole("button", { name: "Restore" })).toHaveCount(
    0,
  );
});

test("a shifted load: a change with its before and after, then a decision to accept, with what would flip it, that the next run doesn't find again", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await mock.configure({ findingsShift: true });

  // The change: what moved between two loads, as recorded and as now.
  await page.goto(O);
  await row(page, /Invoice rows went from 65 to 90/).click();
  const pair = main(page).getByRole("region", { name: "Before and after" });
  await expect(pair).toContainText("As recorded");
  await expect(pair).toContainText("Read on");
  await expect(pair).toContainText("65");
  await expect(pair).toContainText("90");

  // The decision: its options are the model's judgement, tagged so; a
  // person accepts one.
  await page.goto(O);
  await row(page, /65 before, 90 now/).click();
  await expect(main(page).getByText("Written by the model")).toBeVisible();
  const options = main(page).getByRole("list", { name: "Options" });
  await expect(options.getByRole("listitem")).toHaveCount(3);
  await expect(options.getByText("Model’s judgement, not proven")).toHaveCount(
    2,
  );
  await expect(options).toContainText(
    "Ask sales which of the new customers have signed",
  );
  await expect(options).toContainText("Do nothing");

  // What would flip it: a margin of a claim and a removal the engine verified.
  const flips = main(page).getByRole("region", { name: "What would flip it" });
  await expect(flips.locator('[data-flip="threshold"]')).toHaveCount(1);
  await expect(flips.locator('[data-flip="threshold"]')).toContainText(
    "The decision changes when that reaches zero.",
  );
  await expect(flips.locator('[data-flip="verified"]')).toHaveCount(1);

  await options
    .getByRole("button", {
      name: "Accept: Ask sales which of the new customers have signed",
    })
    .click();
  await expect(options.getByText("Accepted")).toBeVisible();
  await expect(options.getByRole("button", { name: /^Accept:/ })).toHaveCount(
    0,
  );
  await expect(
    sidebar(page).getByRole("heading", { name: "Kept" }),
  ).toBeVisible();

  // The next run doesn't find it: it no longer holds, and says so.
  await mock.configure({ findingsRefound: false });
  await page.goto(O);
  const gone = main(page).getByRole("region", { name: "No longer holds" });
  await expect(gone).toContainText("65 before, 90 now");
  await gone.getByRole("link", { name: /65 before, 90 now/ }).click();
  await expect(main(page).getByText("No longer holds").first()).toBeVisible();
  await expect(
    main(page).getByText("It wasn’t found again when its data was measured."),
  ).toBeVisible();
});

test("an emerging finding says since when and over how many loads", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await mock.configure({ findingsEmerging: true });
  await page.goto(O);
  await row(page, /has been moving for 40 loads/).click();
  await expect(
    main(page).getByText("Since Mar 1, 2026, over 40 loads."),
  ).toBeVisible();
  await expect(main(page).getByText("Rising.")).toBeVisible();
});

test("says where the run stands: nothing yet, in progress, stopped, failed, paused, waiting, every type too broad, budget spent, and switched off", async ({
  page,
}) => {
  await signIn(page);
  // Before a load is current, there is nothing to find findings in.
  await page.goto(O);
  await expect(
    main(page).getByRole("heading", { name: "No current load yet" }),
  ).toBeVisible();

  await loadContracts(page);
  const says = async (
    config: Parameters<typeof mock.configure>[0],
    text: string | RegExp,
  ) => {
    await mock.configure(config);
    await page.goto(`${O}?tab=health`);
    await expect(main(page).getByText(text).first()).toBeVisible();
  };
  await says({ findingsRun: "pending" }, "Nothing has run yet");
  await says({ findingsRun: "busy" }, "A run is in progress.");
  await says(
    { findingsRun: "incomplete" },
    "The last run stopped at a limit and carries on next time.",
  );
  await says(
    { findingsRun: "failed" },
    "The last run failed. These are from earlier runs.",
  );
  await says(
    { findingsRun: "paused" },
    /Runs are paused: the database is starting or its queries are paused\./,
  );
  await says(
    { findingsRun: "skipped" },
    "Every measure was skipped",
  );
  await expect(
    main(page).getByText(/types too broad for it, a spent budget/),
  ).toBeVisible();
  await says(
    { findingsRun: null, findingsSpent: true },
    "Some measures were skipped because this month’s budget is spent.",
  );
  // The findings it already has stay in view under a note.
  await expect(row(page, /65 Invoices break/)).toBeVisible();
  await says(
    { findingsSpent: false, findingsEnabled: false },
    "Decisions are off",
  );
});

test("a lead: why it fits and why it was missed, Following up, a dismissal that needs its reason, and acted on", async ({
  page,
}) => {
  await signIn(page);
  await loadContracts(page);
  await page.goto(`${O}?tab=leads`);
  await row(page, /Merriweather Pharmacy Ltd/).click();
  // Its subject is named, and links to its page.
  await expect(
    main(page)
      .getByText("About")
      .locator("..")
      .getByRole("link", { name: "Merriweather Pharmacy Ltd" })
      .first(),
  ).toHaveAttribute("href", /\/explore\/ont_acme_contracts\/entities\//);
  await expect(
    main(page).getByRole("region", { name: "Why it fits" }),
  ).toBeVisible();
  // Without a success the lead says "Not pursued", never "Missed".
  await expect(
    main(page).getByRole("region", { name: "Why it was missed" }),
  ).toContainText("Not pursued: no later success is recorded.");

  await main(page).getByRole("button", { name: "Following up" }).click();
  await expect(main(page).getByText("Following up").first()).toBeVisible();
  await expect(
    main(page).getByRole("button", { name: "Following up" }),
  ).toHaveCount(0);

  // A lead is dismissed with a reason, which the dialog insists on.
  await main(page).getByRole("button", { name: "Dismiss" }).click();
  const dialog = page.getByRole("dialog", { name: "Dismiss this lead" });
  await expect(dialog.getByRole("button", { name: "Dismiss" })).toBeDisabled();
  await dialog.getByRole("radio", { name: /^Already handled/ }).check();
  await dialog.getByRole("button", { name: "Dismiss" }).click();
  await expect(main(page).getByRole("button", { name: "Undo" })).toBeVisible();
  await expect(main(page).getByRole("button", { name: "Restore" })).toBeVisible(
    {
      timeout: 15_000,
    },
  );

  // A gap that stops holding while it still fits: acted on, under No longer holds.
  await mock.configure({ findingsLeadActed: true });
  await page.goto(`${O}?tab=leads`);
  const gone = main(page).getByRole("region", { name: "No longer holds" });
  await expect(gone).toContainText("Vantor Partners");
  await expect(gone).toContainText("Acted on");
});
