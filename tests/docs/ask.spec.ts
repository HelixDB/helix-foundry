import type { Page } from "@playwright/test";
import { expect, mock, test } from "../e2e/support/mock";
import {
  CONTRACTS,
  answered,
  ask,
  caption,
  click,
  composer,
  loadContract,
  poster,
  saveVideo,
  shot,
  type,
  videoPage,
} from "./support";

// docs: foundry/ask (Founder's page: a new chat with the load's suggested
// questions, and a thread: the message, the Analyst's steps, the answer
// with its sources, and the threads in the sidebar). The mock's Founder asks
// the Analyst a message about contracts, customers or invoices.

const QUESTION = "Which customer signed the services contract?";

const newThread = (page: Page) =>
  expect(
    page.getByRole("heading", {
      level: 1,
      name: "What do you want to know about Customer contracts?",
    }),
  ).toBeVisible();

test("ask: a new thread and a thread", async ({ page }) => {
  await mock.configure({
    loadStepMs: 200,
    askStepMs: 250,
    agentStepMs: 100,
    agentDeltaMs: 10,
  });
  await loadContract(page);
  // The load's version, read once, names the suggestions.
  await page.goto(`${CONTRACTS}/versions/ver_seed_3`);
  await expect(
    page.getByRole("heading", { level: 1, name: "Version 3" }),
  ).toBeVisible();
  await page
    .getByRole("navigation", { name: "Main navigation" })
    .getByRole("link", { name: "Founder", exact: true })
    .click();
  await newThread(page);
  const suggestions = page.getByRole("group", { name: "Suggested questions" });
  await expect(suggestions.getByRole("button").first()).toBeVisible();
  await shot(page, "ask", "new-thread");

  // A first thread, then a second one: both in the sidebar.
  await ask(page, "How many invoices are past due?");
  await page.getByRole("link", { name: "New chat" }).click();
  await newThread(page);
  await ask(page, QUESTION);
  await page.waitForTimeout(800);
  await shot(page, "ask", "thread");
});

test("ask: video", async ({ browser, page: setup }) => {
  await mock.configure({
    loadStepMs: 200,
    askStepMs: 700,
    agentStepMs: 400,
    agentDeltaMs: 40,
  });
  await loadContract(setup);
  const page = await videoPage(browser, "Ask your data");
  await page.goto("/");
  await newThread(page);
  await caption(
    page,
    "Foundry opens on Founder, which reads the ontology's current load",
    2400,
  );
  await caption(page, "Ask in your words, or start from a suggestion", 2200);
  const form = composer(page);
  await type(form.getByRole("textbox", { name: "Message" }), QUESTION);
  await click(form.getByRole("button", { name: "Send", exact: true }));
  await caption(
    page,
    "Founder asks the Analyst: each step shows what it read, as it runs",
  );
  await answered(page, QUESTION);
  await page.waitForTimeout(1500);
  await poster(page, "ask", "ask");
  await caption(page, "The answer cites its sources: open any of them", 2600);
  await caption(page, "Follow up in the same thread");
  const next = "What is that customer billed?";
  await type(composer(page).getByRole("textbox", { name: "Message" }), next);
  await click(
    composer(page).getByRole("button", { name: "Send", exact: true }),
  );
  await answered(page, next);
  await page.waitForTimeout(1500);
  await caption(page, "Threads stay in the sidebar, newest first", 2600);
  await saveVideo(page, "ask", "ask");
});
