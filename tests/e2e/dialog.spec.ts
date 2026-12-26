import { readFile } from "node:fs/promises";
import { expect, test, type Page } from "@playwright/test";
import { build } from "esbuild";

// The kit's Dialog (src/web/kit/Dialog.tsx) refusing to close: a caller with
// work under way says no in `beforeClose`, and whichever way it was asked
// (Escape, twice too, Close, Cancel, the backdrop, a drawer's flick) nothing
// has moved: it stays open and modal, and its onClose never ran. Once the
// work is done each closes it.

let script = "",
  css = "";
test.beforeAll(async () => {
  const [bundled, ...styles] = await Promise.all([
    build({
      entryPoints: ["tests/e2e/support/dialog-host.tsx"],
      bundle: true,
      write: false,
      format: "iife",
      platform: "browser",
      jsx: "automatic",
      define: { "process.env.NODE_ENV": '"production"' },
      logLevel: "silent",
    }),
    readFile("src/web/workspace.css", "utf8"),
    readFile("src/web/kit/kit.css", "utf8"),
  ]);
  script = bundled.outputFiles[0]!.text;
  css = styles.join("\n");
});

const dialog = (page: Page) => page.getByRole("dialog", { name: "Sending" });

async function open(page: Page, variant: "center" | "drawer") {
  await page.setContent(
    `<!doctype html><style>${css}</style><div id="root" data-variant="${variant}"></div>`,
  );
  await page.addScriptTag({ content: script });
  await page.getByRole("button", { name: "Open" }).click();
  await expect(dialog(page)).toBeVisible();
}

/** Refused `n` times so far: open, modal, no copy of it leaving. */
async function stays(page: Page, n: number) {
  await expect(dialog(page).getByRole("status")).toHaveText(`${n} refused`);
  await expect(dialog(page)).toBeVisible();
  expect(await dialog(page).evaluate((d) => d.matches(":modal"))).toBe(true);
  await expect(page.locator("dialog[data-closing]")).toHaveCount(0);
  await expect(page.locator("output")).toHaveText("0 closed");
}
async function closes(page: Page) {
  await expect(page.locator("dialog")).toHaveCount(0);
  await expect(page.locator("output")).toHaveText("1 closed");
  await expect(page.getByRole("button", { name: "Open" })).toBeFocused();
}

const WAYS: Record<string, (page: Page) => Promise<void>> = {
  Escape: (page) => page.keyboard.press("Escape"),
  Close: (page) => dialog(page).getByRole("button", { name: "Close" }).click(),
  Cancel: (page) =>
    dialog(page).getByRole("button", { name: "Cancel" }).click(),
  "the backdrop": (page) => page.mouse.click(5, 5),
};

for (const [name, ask] of Object.entries(WAYS))
  test(`${name} leaves it open while its caller refuses, and closes it after`, async ({
    page,
  }) => {
    await open(page, "center");
    await ask(page);
    await stays(page, 1);
    // Asked again with nothing else pressed: the browser closes a dialog on
    // its own at a second Escape.
    await ask(page);
    await stays(page, 2);
    await dialog(page).getByLabel("Busy").uncheck();
    await ask(page);
    await closes(page);
  });

test("a second Escape keeps the focus where it was", async ({ page }) => {
  await open(page, "center");
  const cancel = dialog(page).getByRole("button", { name: "Cancel" });
  await cancel.focus();
  for (let i = 1; i <= 3; i++) {
    await page.keyboard.press("Escape");
    await stays(page, i);
    await expect(cancel).toBeFocused();
  }
});

test("a drawer flicked away settles back while its caller refuses, and goes after", async ({
  browser,
}) => {
  const context = await browser.newContext({
      hasTouch: true,
      viewport: { width: 390, height: 844 },
    }),
    page = await context.newPage(),
    touch = await context.newCDPSession(page);
  await open(page, "drawer");
  const card = dialog(page).locator(".hf-dialog-card"),
    left = async () => Math.round((await card.boundingBox())!.x);
  // At rest: its enter has played.
  await card.evaluate((c) =>
    Promise.all(c.getAnimations().map((a) => a.finished)),
  );
  const rest = await left();
  const flick = async () => {
    const at = (x: number) => [{ x, y: 500 }];
    await touch.send("Input.dispatchTouchEvent", {
      type: "touchStart",
      touchPoints: at(120),
    });
    for (const x of [160, 220, 290, 370])
      await touch.send("Input.dispatchTouchEvent", {
        type: "touchMove",
        touchPoints: at(x),
      });
    await touch.send("Input.dispatchTouchEvent", {
      type: "touchEnd",
      touchPoints: [],
    });
  };
  await flick();
  await stays(page, 1);
  await expect.poll(left).toBe(rest);
  await dialog(page).getByLabel("Busy").uncheck();
  await flick();
  await closes(page);
  await context.close();
});
