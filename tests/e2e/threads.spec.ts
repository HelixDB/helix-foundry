import type { Page } from "@playwright/test";
import type { FoundryAgentThread, FoundryThreadAutoSettle } from "@/shared/wfe";
import {
  createFirstOntology,
  createWorkspace,
  expect,
  mock,
  postToWfe,
  signIn,
  startFounderThread,
  test,
} from "./support/mock";

// How a person keeps Founder's threads in the sidebar (founder-threads.tsx,
// thread-organize.ts), against the mock's routes: the Threads head's New…
// (New thread, New group), a row's context menu pinning, settling and
// moving it to a group, a group's menu renaming and deleting it, and
// Settings › Threads' auto-settle, which moves threads idle for that long
// to Settled. What they keep is the WFE's, so a reload shows it again; which
// groups are closed and whether Settled is open are this browser's. The
// threads show under the sections wherever the section has no panel.

const A = "/ask/ont_acme_contracts";
/** The sidebar's threads. */
const threadsOf = (page: Page) =>
  page
    .getByRole("region", { name: "Threads" })
    .getByRole("navigation", { name: "Threads" });
const menuOf = (page: Page) => page.getByRole("menu", { name: /^Thread: / });
/** Opens a row's context menu and picks `item` in it. */
async function pick(page: Page, row: RegExp, item: string) {
  await threadsOf(page).getByRole("link", { name: row }).click({
    button: "right",
  });
  await menuOf(page).getByRole("menuitem", { name: item, exact: true }).click();
  await expect(menuOf(page)).toHaveCount(0);
}
const FIRST = /^What ontologies do I have/,
  SECOND = /^Which loads are current/;

/** The id of Ada's thread whose title `title` matches, as the WFE lists it. */
async function threadId(page: Page, title: RegExp) {
  const res = await page.request.get(
    "/papi/v1/workspaces/ws_acme/foundry/agent/threads",
  );
  const { threads } = (await res.json()) as { threads: FoundryAgentThread[] };
  return threads.find((t) => title.test(t.title || ""))!.id;
}

/** Two of Ada's threads, ended, on Founder's page. */
async function twoThreads(page: Page) {
  await mock.configure({ agentStepMs: 60, agentDeltaMs: 10 });
  await signIn(page);
  await startFounderThread(page, "What ontologies do I have?");
  await startFounderThread(page, "Which loads are current?");
  await page.goto(A);
  const threads = threadsOf(page);
  await expect(threads.getByRole("link", { name: FIRST })).toBeVisible();
  // Ended: a working thread can't be settled.
  await expect(threads.getByRole("img", { name: "Working" })).toHaveCount(0, {
    timeout: 20_000,
  });
  return threads;
}

test("shows the threads under the sections wherever the section has no panel, under Agents' list on its pages", async ({
  page,
}) => {
  await signIn(page);
  const threads = page.getByRole("region", { name: "Threads" });
  for (const path of [A, "/dashboards"]) {
    await page.goto(path);
    await expect(
      threads.getByRole("heading", { name: "Threads" }),
    ).toBeVisible();
    await expect(page.getByRole("region", { name: "Agents" })).toHaveCount(0);
  }
  // On /agents, the agents above them, one handle moving both.
  await page.goto("/agents");
  await expect(page).toHaveURL(/\/agents\/new$/);
  const agents = page.getByRole("region", { name: "Agents" });
  await expect(agents).toBeVisible();
  await expect(threads).toBeVisible();
  expect((await agents.boundingBox())!.y).toBeLessThan(
    (await threads.boundingBox())!.y,
  );
  await expect(
    page.getByRole("separator", { name: "Resize Agents and Threads" }),
  ).toBeVisible();
  // A section with a panel shows the panel instead.
  for (const path of ["/data", "/ontology/ont_acme_contracts", "/settings"]) {
    await page.goto(path);
    await expect(page.locator(".hf-section-panel")).toBeVisible();
    await expect(threads).toHaveCount(0);
  }
});

test("New… starts a new thread or a group", async ({ page }) => {
  await signIn(page);
  await page.goto(A);
  const threads = page.getByRole("region", { name: "Threads" });
  await threads.getByRole("button", { name: "New…" }).click();
  const menu = page.getByRole("menu", { name: "New…" });
  await expect(menu.getByRole("menuitem")).toHaveText([
    "New thread",
    "New group",
  ]);
  await menu.getByRole("menuitem", { name: "New thread" }).click();
  await expect(page).toHaveURL(/\/ask\/ont_acme_contracts\?new=1$/);
  await expect(page.getByRole("link", { name: "New chat" })).toHaveAttribute(
    "aria-current",
    "page",
  );
  // New group names it in place: Escape makes none, Enter makes it.
  await threads.getByRole("button", { name: "New…" }).click();
  await menu.getByRole("menuitem", { name: "New group" }).click();
  const name = threads.getByRole("textbox", { name: "Name for New group" });
  await expect(name).toBeFocused();
  await name.fill("Pricing");
  await name.press("Escape");
  await expect(name).toHaveCount(0);
  await expect(threads.getByRole("button", { name: /^Pricing/ })).toHaveCount(
    0,
  );
  await threads.getByRole("button", { name: "New…" }).click();
  await menu.getByRole("menuitem", { name: "New group" }).click();
  await name.fill("Pricing");
  await name.press("Enter");
  const folder = threads.getByRole("button", { name: /^Pricing/ });
  await expect(folder).toHaveText("Pricing0");
  // A name taken whatever its case is refused, as the WFE refuses it.
  await threads.getByRole("button", { name: "New…" }).click();
  await menu.getByRole("menuitem", { name: "New group" }).click();
  await name.fill("pricing");
  await name.press("Enter");
  await expect(
    page.getByText("You already have a group called “Pricing”."),
  ).toBeVisible();
  // The WFE keeps it.
  await page.reload();
  await expect(folder).toHaveText("Pricing0");
});

test("a row's menu pins and unpins a thread, settles and unsettles it, and the WFE keeps each", async ({
  page,
}) => {
  const threads = await twoThreads(page);
  const pinned = threads.getByRole("list", { name: "Pinned" });

  // Pin: Pinned first, the rest under it as Other threads.
  await expect(threads.getByRole("list", { name: "Threads" })).toHaveCount(1);
  await threads.getByRole("link", { name: FIRST }).click({ button: "right" });
  await expect(menuOf(page).getByRole("menuitem")).toHaveText([
    "Open",
    "Open to the side",
    "Open in new browser tab",
    "Copy link",
    "Pin",
    "Settle",
    "New group…",
    "Delete",
  ]);
  await menuOf(page).getByRole("menuitem", { name: "Pin" }).click();
  await expect(pinned.getByRole("link")).toHaveText([FIRST]);
  await expect(
    threads.getByRole("list", { name: "Other threads" }).getByRole("link"),
  ).toHaveText([SECOND]);
  await page.reload();
  await expect(pinned.getByRole("link")).toHaveText([FIRST]);
  // A pinned thread offers Unpin, and never settles.
  await threads.getByRole("link", { name: FIRST }).click({ button: "right" });
  await expect(
    menuOf(page).getByRole("menuitem", { name: "Pin", exact: true }),
  ).toHaveCount(0);
  await menuOf(page).getByRole("menuitem", { name: "Unpin" }).click();
  await expect(pinned).toHaveCount(0);
  await expect(
    threads.getByRole("list", { name: "Threads" }).getByRole("link"),
  ).toHaveCount(2);

  // Settle: it leaves the list for Settled, closed, which counts it.
  const settled = threads.getByRole("button", { name: /^Settled/ });
  await expect(settled).toHaveCount(0);
  await pick(page, SECOND, "Settle");
  await expect(settled).toHaveText("Settled1");
  await expect(
    threads.getByRole("list", { name: "Threads" }).getByRole("link"),
  ).toHaveText([FIRST]);
  await page.reload();
  await expect(settled).toHaveText("Settled1");
  await settled.click();
  const settledList = threads.getByRole("list", { name: "Settled threads" });
  await expect(settledList.getByRole("link")).toHaveText([SECOND]);
  // Opened, it stays open in this browser.
  await page.reload();
  await expect(settled).toHaveAttribute("aria-expanded", "true");
  // Unsettle brings it back, and it stays back.
  await settledList
    .getByRole("link", { name: SECOND })
    .click({ button: "right" });
  await expect(
    menuOf(page).getByRole("menuitem", { name: "Settle", exact: true }),
  ).toHaveCount(0);
  await menuOf(page).getByRole("menuitem", { name: "Unsettle" }).click();
  await expect(settled).toHaveCount(0);
  await page.reload();
  await expect(
    threads.getByRole("list", { name: "Threads" }).getByRole("link"),
  ).toHaveCount(2);
  await expect(settled).toHaveCount(0);

  // Opening a settled thread opens Settled, its row current.
  await pick(page, FIRST, "Settle");
  await settled.click();
  await expect(settled).toHaveAttribute("aria-expanded", "false");
  await page.goto("/dashboards");
  await page.goto(`${A}?chat=${await threadId(page, FIRST)}`);
  await expect(settled).toHaveAttribute("aria-expanded", "true");
  await expect(
    threads
      .getByRole("list", { name: "Settled threads" })
      .getByRole("link", { name: FIRST }),
  ).toHaveAttribute("aria-current", "page");
});

test("moves threads into groups and out, from a row's menu, and renames and deletes a group", async ({
  page,
}) => {
  const threads = await twoThreads(page);
  // New group… from a row makes the group and moves the thread into it.
  await threads.getByRole("link", { name: FIRST }).click({ button: "right" });
  await menuOf(page).getByRole("menuitem", { name: "New group…" }).click();
  const name = threads.getByRole("textbox", { name: "Name for New group" });
  await name.fill("Pricing");
  await name.press("Enter");
  const pricing = threads.getByRole("list", { name: "Pricing" });
  await expect(pricing.getByRole("link")).toHaveText([FIRST]);
  await expect(
    threads.getByRole("list", { name: "Other threads" }).getByRole("link"),
  ).toHaveText([SECOND]);

  // The menu lists the groups, the thread's own checked, and No group.
  await threads.getByRole("link", { name: FIRST }).click({ button: "right" });
  await expect(
    menuOf(page).getByRole("menuitemradio", { name: "Pricing" }),
  ).toHaveAttribute("aria-checked", "true");
  await expect(
    menuOf(page).getByRole("menuitem", { name: "No group" }),
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await threads.getByRole("link", { name: SECOND }).click({ button: "right" });
  await expect(
    menuOf(page).getByRole("menuitemradio", { name: "Pricing" }),
  ).toHaveAttribute("aria-checked", "false");
  await expect(
    menuOf(page).getByRole("menuitem", { name: "No group" }),
  ).toHaveCount(0);
  await menuOf(page).getByRole("menuitemradio", { name: "Pricing" }).click();
  // Newest first, and the mock stamps each reply's end when a read sees it,
  // so the two may come in either order.
  await expect(pricing.getByRole("link")).toHaveCount(2);
  await expect(pricing.getByRole("link", { name: FIRST })).toBeVisible();
  await expect(pricing.getByRole("link", { name: SECOND })).toBeVisible();
  await expect(
    threads.getByRole("list", { name: "Other threads" }),
  ).toHaveCount(0);
  // The WFE keeps them there.
  await page.reload();
  await expect(pricing.getByRole("link")).toHaveCount(2);

  // A group's folder closes, remembered in this browser, and counts what it
  // holds.
  const folder = threads.getByRole("button", { name: /^Pricing/ });
  await expect(folder).toHaveText("Pricing2");
  await folder.click();
  await expect(folder).toHaveAttribute("aria-expanded", "false");
  await expect(pricing).toHaveCount(0);
  await page.reload();
  await expect(folder).toHaveAttribute("aria-expanded", "false");
  // Opening one of its threads opens it.
  await page.goto("/dashboards");
  await page.goto(`${A}?chat=${await threadId(page, FIRST)}`);
  await expect(folder).toHaveAttribute("aria-expanded", "true");

  // No group takes one out.
  await pick(page, SECOND, "No group");
  await expect(pricing.getByRole("link")).toHaveText([FIRST]);
  await expect(
    threads.getByRole("list", { name: "Other threads" }).getByRole("link"),
  ).toHaveText([SECOND]);

  // Rename, in place: Escape keeps the name, Enter saves it.
  await threads
    .getByRole("button", { name: "More actions for Pricing" })
    .click();
  await page.getByRole("menuitem", { name: "Rename" }).click();
  const rename = threads.getByRole("textbox", { name: "Name for Pricing" });
  await expect(rename).toBeFocused();
  await rename.fill("Renewals");
  await rename.press("Escape");
  await expect(folder).toHaveText("Pricing1");
  await threads
    .getByRole("button", { name: "More actions for Pricing" })
    .click();
  await page.getByRole("menuitem", { name: "Rename" }).click();
  await rename.fill("Renewals");
  await rename.press("Enter");
  const renewals = threads.getByRole("button", { name: /^Renewals/ });
  await expect(renewals).toHaveText("Renewals1");
  await expect(renewals).toBeFocused();
  await page.reload();
  await expect(renewals).toHaveText("Renewals1");

  // Deleting the group keeps its threads, ungrouped.
  await threads
    .getByRole("button", { name: "More actions for Renewals" })
    .click();
  await page.getByRole("menuitem", { name: "Delete group" }).click();
  await expect(renewals).toHaveCount(0);
  await expect(
    threads.getByRole("list", { name: "Threads" }).getByRole("link"),
  ).toHaveCount(2);
  await page.reload();
  await expect(renewals).toHaveCount(0);
  await expect(
    threads.getByRole("list", { name: "Threads" }).getByRole("link"),
  ).toHaveCount(2);
});

test("puts back a change the WFE refuses, saying why", async ({ page }) => {
  const threads = await twoThreads(page);
  await page.route("**/papi/**/agent/threads/*", (route) =>
    route.request().method() === "PATCH"
      ? route.fulfill({
          status: 503,
          json: { code: 14, message: "the threads are unavailable" },
        })
      : route.fallback(),
  );
  await pick(page, FIRST, "Pin");
  await expect(page.getByText("the threads are unavailable")).toBeVisible();
  await expect(threads.getByRole("list", { name: "Pinned" })).toHaveCount(0);
  await expect(
    threads.getByRole("list", { name: "Threads" }).getByRole("link"),
  ).toHaveCount(2);
});

test("Settings › Threads sets how long a thread idles before it settles, and the sidebar follows", async ({
  page,
}) => {
  // Threads of every age, as the WFE lists them with the setting.
  let autoSettle: FoundryThreadAutoSettle | undefined;
  const ago = (hours: number) =>
    new Date(Date.now() - hours * 3_600_000).toISOString();
  const chat = (id: string, title: string, at: string): FoundryAgentThread => ({
    id,
    title,
    createdAt: at,
    updatedAt: at,
  });
  const listed = [
    chat("thr_now", "Asked just now", ago(0)),
    chat("thr_hours", "Asked hours ago", ago(3)),
    chat("thr_days", "Asked days ago", ago(48)),
    chat("thr_weeks", "Asked weeks ago", ago(24 * 10)),
  ];
  await page.route(
    (url) => url.pathname.endsWith("/foundry/agent/threads"),
    (route) =>
      route.request().method() === "GET"
        ? route.fulfill({
            json: { threads: listed, ...(autoSettle && { autoSettle }) },
          })
        : route.fallback(),
  );
  const saved: unknown[] = [];
  await page.route(
    (url) => url.pathname.endsWith("/foundry/agent/thread-settings"),
    (route) => {
      const body = route.request().postDataJSON() as {
        autoSettle: FoundryThreadAutoSettle;
      };
      saved.push(body);
      autoSettle = body.autoSettle;
      return route.fulfill({ json: body });
    },
  );
  await signIn(page);
  const recent = async (titles: string[]) => {
    await page.goto(A);
    await expect(
      threadsOf(page).getByRole("list", { name: "Threads" }).getByRole("link"),
    ).toHaveText(titles.map((t) => new RegExp(`^${t}`)));
  };
  // Never set, a day.
  await recent(["Asked just now", "Asked hours ago"]);
  await expect(
    threadsOf(page).getByRole("button", { name: /^Settled/ }),
  ).toHaveText("Settled2");

  // Settings › Threads, in Personal: the choices, a day checked.
  await page.goto("/settings");
  await page
    .getByRole("navigation", { name: "Settings pages" })
    .getByRole("link", { name: "Threads" })
    .click();
  await expect(page).toHaveURL(/\/settings\/threads$/);
  await expect(
    page.getByRole("heading", { level: 1, name: "Threads" }),
  ).toBeVisible();
  const choices = page.getByRole("radiogroup", { name: "Auto-settle" });
  await expect(choices.getByRole("radio")).toHaveText([
    "Off",
    "1 hour",
    "1 day",
    "3 days",
    "1 week",
  ]);
  await expect(choices.getByRole("radio", { name: "1 day" })).toHaveAttribute(
    "aria-checked",
    "true",
  );
  const choose = async (name: string, value: FoundryThreadAutoSettle) => {
    await page.goto("/settings/threads");
    await choices.getByRole("radio", { name, exact: true }).click();
    await expect(
      page.getByText(
        name === "Off"
          ? "Auto-settle turned off"
          : `Threads now settle after ${name}`,
      ),
    ).toBeVisible();
    expect(saved.at(-1)).toEqual({ autoSettle: value });
  };
  await choose("1 hour", "FOUNDRY_THREAD_AUTO_SETTLE_HOUR");
  await recent(["Asked just now"]);
  await choose("1 week", "FOUNDRY_THREAD_AUTO_SETTLE_WEEK");
  await recent(["Asked just now", "Asked hours ago", "Asked days ago"]);
  // Off: nothing settles on its own, so there is no Settled.
  await choose("Off", "FOUNDRY_THREAD_AUTO_SETTLE_OFF");
  await recent([
    "Asked just now",
    "Asked hours ago",
    "Asked days ago",
    "Asked weeks ago",
  ]);
  await expect(
    threadsOf(page).getByRole("button", { name: /^Settled/ }),
  ).toHaveCount(0);
});

test("the WFE keeps the auto-settle setting", async ({ page }) => {
  await signIn(page);
  await page.goto("/settings/threads");
  const choices = page.getByRole("radiogroup", { name: "Auto-settle" });
  await choices.getByRole("radio", { name: "3 days" }).click();
  await expect(page.getByText("Threads now settle after 3 days")).toBeVisible();
  await page.reload();
  await expect(choices.getByRole("radio", { name: "3 days" })).toHaveAttribute(
    "aria-checked",
    "true",
  );
});

test("keeps each workspace's own closed groups and dismissed cards as the workspace switches", async ({
  page,
}) => {
  await signIn(page);
  await expect(threadsOf(page)).toBeVisible();
  await createWorkspace(page, "Globex");
  await expect(page).toHaveURL(/\/ontology\/new$/);
  await createFirstOntology(page);
  const { workspaces } = (await (
    await page.request.get("/papi/v1/workspaces")
  ).json()) as { workspaces: { id: string; displayName: string }[] };
  const globex = workspaces.find((w) => w.displayName === "Globex")!.id;
  const group = async (ws: string, name: string) =>
    (
      (await postToWfe(
        page,
        `/v1/workspaces/${ws}/foundry/agent/thread-groups`,
        { name, clientToken: `e2e-${name}` },
      )) as { group: { id: string } }
    ).group.id;
  const deals = await group("ws_acme", "Deals"),
    old = await group(globex, "Old"),
    renewals = await group(globex, "Renewals");
  const choose = async (from: string, to: string) => {
    await page
      .getByRole("button", { name: `Account and workspace: ${from}` })
      .click();
    await page.getByRole("menuitemradio", { name: to }).click();
    await expect(
      page.getByRole("button", { name: `Account and workspace: ${to}` }),
    ).toBeVisible();
  };
  const folder = (name: string) =>
    threadsOf(page).getByRole("button", {
      name: new RegExp(`^${name}\\s*\\d*$`),
    });
  // What this browser keeps of each, by workspace.
  const kept = () =>
    page.evaluate(
      (ids) =>
        ids.map((ws) => [
          localStorage.getItem(`foundry.founder.groups.closed:${ws}`),
          localStorage.getItem(`foundry.review.nudge.v1:${ws}`),
        ]),
      ["ws_acme", globex],
    );
  const later = JSON.stringify({ ont_x: { loadId: "load_x", open: 3 } });
  await page.evaluate(
    ([ws, value]) =>
      localStorage.setItem(`foundry.review.nudge.v1:${ws}`, value!),
    [globex, later],
  );
  await page.goto("/ask");
  await folder("Old").click();
  await expect(folder("Old")).toHaveAttribute("aria-expanded", "false");
  await expect(folder("Renewals")).toHaveAttribute("aria-expanded", "true");

  await choose("Globex", "Acme");
  await expect(folder("Deals")).toHaveAttribute("aria-expanded", "true");
  await folder("Deals").click();
  await expect(folder("Deals")).toHaveAttribute("aria-expanded", "false");
  expect(await kept()).toEqual([
    [deals, "{}"],
    [old, later],
  ]);

  // Back: its own, and what is closed here from now on is its alone.
  await choose("Acme", "Globex");
  await expect(folder("Old")).toHaveAttribute("aria-expanded", "false");
  await expect(folder("Renewals")).toHaveAttribute("aria-expanded", "true");
  await folder("Renewals").click();
  await expect(folder("Renewals")).toHaveAttribute("aria-expanded", "false");
  expect(await kept()).toEqual([
    [deals, "{}"],
    [`${old} ${renewals}`, later],
  ]);
});
