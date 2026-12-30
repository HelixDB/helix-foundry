import type { Page } from "@playwright/test";
import { expect, loadContracts, mock, signIn, test } from "./support/mock";

// How a page starts: the frame in its HTML, the reads and the token made
// ready beside the session, and the other pages' code once it has rendered.

test("the shell's frame is in the HTML of a page that has it", async ({
  page,
}) => {
  const html = async (path: string) => (await page.request.get(path)).text();
  for (const path of ["/ask", "/dashboards", "/settings/members"]) {
    const body = await html(path);
    expect(body, path).toContain('aria-label="Loading Helix Foundry"');
  }
  // The gate pages have no shell to open on.
  for (const path of ["/login", "/login/sign-up", "/workspaces"]) {
    const body = await html(path);
    expect(body, path).toContain('class="hf-app"');
    expect(body, path).not.toContain("hf-shell");
  }
});

test("the page takes over from its HTML without a mismatch", async ({
  page,
}) => {
  await signIn(page);
  await page.evaluate(() =>
    localStorage.setItem("foundry.sidebar.width", "350"),
  );
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  page.on("console", (m) => {
    if (m.type() === "error") errors.push(m.text());
  });
  // The frame alone, until the session answers: as wide as the sidebar.
  let answer = () => {};
  const held = new Promise<void>((r) => (answer = r));
  await page.route("**/papi/v1/whoami", async (route) => {
    await held;
    await route.continue();
  });
  await page.goto("/dashboards");
  const frame = page.getByRole("status", { name: "Loading Helix Foundry" });
  await expect(frame).toBeVisible();
  const width = async () =>
    (await page.locator(".hf-sidebar").first().boundingBox())?.width;
  expect(await width()).toBe(350);
  answer();
  await expect(
    page.getByRole("heading", { level: 1, name: "Dashboards" }),
  ).toBeVisible();
  await expect(frame).toHaveCount(0);
  expect(await width()).toBe(350);
  expect(errors).toEqual([]);
});

test("the frame's bones never go once they show", async ({ page }) => {
  await signIn(page);
  // Each answer the frame waits for replaces it: the session's after the
  // bones show, the workspaces' soon after, and the page's a while later.
  const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));
  let answered = () => {};
  const whoami = new Promise<void>((r) => (answered = r));
  await page.route("**/papi/v1/whoami", async (route) => {
    await wait(900);
    await route.continue();
    answered();
  });
  await page.route("**/papi/v1/workspaces?*", async (route) => {
    await whoami;
    await wait(150);
    await route.continue();
  });
  await page.route("**/foundry/ontologies", async (route) => {
    await wait(1200);
    await route.continue();
  });
  await page.addInitScript(() => {
    const seen: number[] = ((window as any).bones = []);
    const look = () => {
      const bone = document.querySelector(
        ".hf-shell-skeleton .hf-main .hf-skeleton",
      );
      if (bone) seen.push(Number(getComputedStyle(bone).opacity));
      requestAnimationFrame(look);
    };
    look();
  });
  await page.goto("/dashboards");
  await expect(
    page.getByRole("heading", { level: 1, name: "Dashboards" }),
  ).toBeVisible();
  const seen: number[] = await page.evaluate(() => (window as any).bones);
  const shown = seen.indexOf(1);
  expect(shown).toBeGreaterThan(-1);
  expect(Math.min(...seen.slice(shown))).toBe(1);
});

// What the page asked the API for, as it opened.
function reads(page: Page) {
  const asked: string[] = [];
  page.on("request", (r) => {
    const { pathname } = new URL(r.url());
    if (pathname.startsWith("/papi/"))
      asked.push(`${r.method()} ${pathname.replace("/papi", "")}`);
  });
  return asked;
}

test("reads what the page needs beside the workspaces, once", async ({
  page,
}) => {
  await signIn(page);
  const workspace = "GET /v1/workspaces/ws_acme/foundry";
  for (const [path, read] of [
    ["/dashboards", `${workspace}/dashboards`],
    [
      "/ontology/ont_acme_contracts",
      `${workspace}/ontologies/ont_acme_contracts/loads`,
    ],
    ["/ask", `${workspace}/ontologies/ont_acme_contracts/loads`],
  ] as const) {
    // The list of workspaces, which opens the shell, is held back.
    let answer = () => {};
    const held = new Promise<void>((r) => (answer = r));
    await page.route("**/papi/v1/workspaces?*", async (route) => {
      await held;
      await route.continue();
    });
    const asked = reads(page);
    await page.goto(path);
    await expect.poll(() => asked, path).toContain(read);
    await expect(
      page.getByRole("status", { name: "Loading Helix Foundry" }),
    ).toBeVisible();
    answer();
    await expect(page.getByRole("button", { name: "Account" })).toBeVisible();
    await expect(page.locator(".hf-route")).toBeVisible();
    expect(
      asked.filter((a) => a === read),
      path,
    ).toHaveLength(1);
    await page.unrouteAll({ behavior: "ignoreErrors" });
  }
});

test("a link to the overview's loads waits for what shows above them", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 100 });
  await signIn(page);
  await loadContracts(page);
  const open = async () => {
    await page.goto("/ontology/ont_acme_contracts#loads");
    await expect(
      page.getByRole("link", { name: "Ask your own question" }),
    ).toBeAttached();
    await expect(page.getByRole("grid", { name: "Loads" })).toBeInViewport();
  };
  await page.goto("/dashboards");
  await open();
  // The questions say whether the setup, above the loads, still shows.
  await page.route("**/ontologies/ont_acme_contracts/questions*", async (r) => {
    await new Promise((done) => setTimeout(done, 1500));
    await r.continue();
  });
  await page.goto("/dashboards");
  await open();
});

test("tabs share one CSRF token, ready before the first change", async ({
  page,
  context,
}) => {
  await signIn(page);
  await page.goto("/dashboards");
  const asked = reads(page);
  const refused: string[] = [];
  page.on("response", (r) => {
    if (r.status() === 403) refused.push(r.url());
  });
  const token = async (tab: Page) => {
    const res = await tab.waitForResponse("**/papi/csrf");
    return (await res.json()).token as string;
  };
  const [first] = await Promise.all([token(page), page.reload()]);
  // Another tab opens: it is given the same token, not one that ends it.
  const other = await context.newPage();
  const [second] = await Promise.all([token(other), other.goto("/dashboards")]);
  expect(second).toBe(first);

  // The first tab's change goes out at once, and once.
  asked.length = 0;
  await page.getByRole("button", { name: "Feedback" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("textbox").fill("It opens at once.");
  await dialog.getByRole("button", { name: "Send feedback" }).click();
  await expect(dialog).toHaveCount(0);
  expect(asked.filter((a) => /csrf|feedback/.test(a))).toEqual([
    "POST /v1/feedback",
  ]);
  expect(refused).toEqual([]);
  expect(await mock.feedback()).toHaveLength(1);
});

test("a first click into another page downloads none of its code", async ({
  page,
}) => {
  await signIn(page);
  const scripts = () =>
    page.evaluate(
      () =>
        performance
          .getEntriesByType("resource")
          .filter((e) => /\/_next\/static\/.*\.js/.test(e.name)).length,
    );
  await page.goto("/ask");
  await expect(page.getByRole("button", { name: "Account" })).toBeVisible();
  // The other pages' code comes in while the browser is idle, then no more.
  let before = -1;
  await expect(async () => {
    const now = await scripts(),
      same = now === before;
    before = now;
    expect(same).toBe(true);
  }).toPass({ intervals: [1500] });
  await page.route("**/_next/static/**/*.js*", (route) => route.abort());
  const nav = page.getByRole("navigation").first();
  for (const [link, heading] of [
    ["Dashboards", "Dashboards"],
    ["Agents", "New agent"],
    ["Ontologies", "Customer contracts"],
    ["Connectors", "Connectors"],
  ] as const) {
    await nav.getByRole("link", { name: link, exact: true }).click();
    await expect(
      page.getByRole("heading", { level: 1, name: heading }),
    ).toBeVisible();
  }
});
