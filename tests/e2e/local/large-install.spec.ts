import { expect, test as base } from "@playwright/test";
import { e2eLocalPorts } from "../../../mock/env";
import { dataTree, startFounderThread } from "../support/mock";

// A local install has no cap on what it holds or asks, so its lists grow
// past what hosted Helix's do: threads past the newest 50 are read with
// Show more and stay through the list's polls, and the documents' tree keeps
// up with the arrow keys over thousands of uploads.

const MOCK = `http://127.0.0.1:${e2eLocalPorts.mock}`;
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

test("shows the threads past the newest 50", async ({ page }) => {
  await fetch(`${MOCK}/__mock/config`, {
    method: "POST",
    body: JSON.stringify({ agentStepMs: 1, agentDeltaMs: 1 }),
  });
  await page.goto("/ask/ont_acme_contracts");
  for (let i = 1; i <= 53; i++)
    await startFounderThread(page, `Chat number ${i}`);
  await page.reload();
  const threads = page.getByRole("navigation", { name: "Threads" }),
    chats = threads.getByRole("link", { name: /^Chat number/ }),
    more = threads.getByRole("button", { name: "Show older threads" });
  await expect(chats).toHaveCount(50);
  await expect(threads.getByText("Chat number 3", { exact: true })).toHaveCount(
    0,
  );

  await more.click();
  await expect(chats).toHaveCount(53);
  await expect(more).toHaveCount(0);

  // The list as it is read again: a chat begun since, the older ones kept.
  await startFounderThread(page, "Chat number 54");
  await expect(chats).toHaveCount(54, { timeout: 20_000 });
});

test("redraws two rows of a set of 2,000 uploads for an arrow key", async ({
  page,
}) => {
  await page.route(
    "**/papi/v1/workspaces/ws_acme/foundry/documents*",
    (route) =>
      route.fulfill({
        json: {
          documents: Array.from({ length: 2000 }, (_, i) => ({
            id: `doc_${i}`,
            setId: "set_acme_general",
            name: `note-${String(i).padStart(4, "0")}.md`,
            mediaType: "text/markdown",
            sizeBytes: "10",
            status: "uploaded",
            createdAt: "2026-10-01T00:00:00Z",
          })),
        },
      }),
  );
  await page.goto("/data/documents");
  const rows = dataTree(page).getByRole("treeitem", { name: /^note-/ });
  await expect(rows).toHaveCount(2000);
  await rows.first().focus();
  await page.evaluate(() => {
    const changed = new Set<string>();
    Object.assign(window, { changed });
    new MutationObserver((records) => {
      for (const r of records)
        changed.add(
          (r.target as Element).closest<HTMLElement>("[role=treeitem]")!.dataset
            .row!,
        );
    }).observe(document.querySelector("[role=tree]")!, {
      subtree: true,
      childList: true,
      attributes: true,
    });
  });
  await page.keyboard.press("ArrowDown");
  await expect(rows.nth(1)).toBeFocused();
  await expect(rows.nth(1)).toHaveAttribute("tabindex", "0");
  expect(
    await page.evaluate(
      () => (window as unknown as { changed: Set<string> }).changed.size,
    ),
  ).toBe(2);
});
