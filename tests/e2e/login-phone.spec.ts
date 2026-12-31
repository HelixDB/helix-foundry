import type { Page } from "@playwright/test";
import { APP_ORIGIN, expect, mock, signIn, test } from "./support/mock";

// The sign-in page on a phone (src/web/sign-in-landing.tsx, remind.tsx): its
// first screen says what Foundry is, shows the demo and holds the ways to
// sign in; under the providers it offers to remind the visitor by email to
// try Foundry on a computer (POST /remind, the mock's door in
// mock/reminders.ts). A computer is asked for none.

const PHONE = { width: 390, height: 844 };
const IPHONE =
  "Mozilla/5.0 (iPhone; CPU iPhone OS 17_1_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.1.2 Mobile/15E148 Safari/604.1";
const X_ON_IPHONE =
  "Mozilla/5.0 (iPhone; CPU iPhone OS 17_1_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 Twitter for iPhone/10.5";
const CONSENT =
  "By sending, you’re agreeing for us to use your email to remind you about Foundry.";
const FORM = "Try it on your computer";
const remind = (page: Page) => page.getByRole("form", { name: FORM });
const SENT =
  /^We’ll email you (today|tomorrow|on \w+|on \d+ \w+) at 9am\. Open it on your computer to start\.$/;

test.describe("on a phone", () => {
  test.use({ viewport: PHONE, userAgent: IPHONE, timezoneId: "Europe/London" });

  test("offers a reminder under its ways to sign in", async ({ page }) => {
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(String(error)));
    await page.goto("/login?return_to=%2Fontology%2Fnew");
    const form = remind(page);
    await expect(form).toBeVisible();
    // What every platform's autofill reads, and a label tied to the field.
    const field = form.getByLabel("Your email");
    for (const [name, value] of [
      ["type", "email"],
      ["name", "email"],
      ["autocomplete", "email"],
      ["inputmode", "email"],
      ["autocapitalize", "none"],
      ["autocorrect", "off"],
      ["spellcheck", "false"],
    ])
      await expect(field).toHaveAttribute(name!, value!);
    // The providers come first, then the reminder, then email and password.
    const google = page.getByRole("button", { name: "Continue with Google" });
    const [formBox, googleBox, emailBox] = await Promise.all([
      form.boundingBox(),
      google.boundingBox(),
      page
        .getByRole("form", { name: "Sign in" })
        .getByLabel("Email")
        .boundingBox(),
    ]);
    expect(googleBox!.y).toBeLessThan(formBox!.y);
    expect(formBox!.y).toBeLessThan(emailBox!.y);
    // Inside the phone's width, field and button on one line.
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
    expect(formBox!.x).toBeGreaterThanOrEqual(0);
    expect(formBox!.x + formBox!.width).toBeLessThanOrEqual(PHONE.width);
    const [fieldBox, buttonBox] = await Promise.all([
      field.boundingBox(),
      form.getByRole("button", { name: "Remind me" }).boundingBox(),
    ]);
    expect(fieldBox!.x + fieldBox!.width).toBeLessThanOrEqual(buttonBox!.x);
    expect(errors).toEqual([]);
  });

  test("reminds an address, once", async ({ page }) => {
    await page.goto("/login");
    const form = remind(page);
    const email = form.getByRole("textbox", { name: "Your email" });
    const consent = form.getByText(CONSENT);
    // The consent shows once something is typed.
    await expect(consent).toBeHidden();
    await email.fill(" Ada.L@Example.com ");
    await expect(consent).toBeVisible();
    await form.getByRole("button", { name: "Remind me" }).click();
    await expect(form.getByText(SENT)).toBeVisible();
    await expect(email).toBeHidden();
    // The field and its button are gone: focus is on what replaced them,
    // which focus reads, so it is no live region to be read twice.
    await expect(form.getByText(SENT)).toBeFocused();
    await expect(form.getByRole("status")).toHaveCount(0);
    expect(await mock.reminders()).toEqual([
      expect.objectContaining({
        email: "ada.l@example.com",
        timeZone: "Europe/London",
        consent: "remind-v1",
        status: "scheduled",
      }),
    ]);
    const { nextSendAt } = (await mock.reminders())[0]!;
    // Asking again keeps the schedule it has.
    await form.getByRole("button", { name: "Use another address" }).click();
    await expect(email).toBeFocused();
    // A failure, said where the field keeps focus, is a live region again.
    await expect(form.getByRole("status")).toHaveText("");
    await email.fill("ada.l@example.com");
    await form.getByRole("button", { name: "Remind me" }).click();
    await expect(form.getByText(SENT)).toBeVisible();
    const kept = await mock.reminders();
    expect(kept).toHaveLength(1);
    expect(kept[0]!.nextSendAt).toBe(nextSendAt);
  });

  test("says why it couldn't", async ({ page }) => {
    await page.goto("/login");
    const form = remind(page);
    const email = form.getByRole("textbox", { name: "Your email" });
    // The browser takes it; the server doesn't.
    await email.fill("ada@localhost");
    await form.getByRole("button", { name: "Remind me" }).click();
    await expect(form.getByRole("status")).toHaveText(
      "That doesn’t look like an email address. Check it and try again.",
    );
    // Typing again clears it.
    await email.fill("ada@example.com");
    await expect(form.getByRole("status")).toHaveText("");

    await mock.configure({ remindersPerHour: 0 });
    await form.getByRole("button", { name: "Remind me" }).click();
    await expect(form.getByRole("status")).toHaveText(
      "Too many reminders asked for just now. Try again in 15 minutes.",
    );
    expect(await mock.reminders()).toEqual([]);
  });

  test("stops once the address signs in", async ({ page }) => {
    await page.goto("/login");
    const form = remind(page);
    await form
      .getByRole("textbox", { name: "Your email" })
      .fill("ada@example.com");
    await form.getByRole("button", { name: "Remind me" }).click();
    await expect(form.getByText(SENT)).toBeVisible();

    await signIn(page);
    await expect
      .poll(async () => (await mock.reminders())[0])
      .toMatchObject({ status: "stopped", stopReason: "signed_in" });
  });

  test("goes where the site takes no reminders", async ({ page }) => {
    await page.route("**/remind", (route) =>
      route.request().method() === "GET"
        ? route.fulfill({ json: { available: false } })
        : route.continue(),
    );
    await page.goto("/login");
    await expect(
      page.getByRole("button", { name: "Continue with Google" }),
    ).toBeVisible();
    await expect(remind(page)).toHaveCount(0);
  });

  test("stays over a failed sign-in's reason", async ({ page }) => {
    await page.goto("/login?error=missing_flow_cookie");
    // Next's route announcer is an alert too.
    await expect(
      page.getByRole("alert").filter({ hasText: "Sign-in didn’t finish" }),
    ).toBeVisible();
    await expect(remind(page)).toBeVisible();
  });

  test("takes only this site's form", async ({ page }) => {
    const body = {
      email: "ada@example.com",
      timeZone: "Europe/London",
      consent: "remind-v1",
    };
    const other = await page.request.post("/remind", {
      data: body,
      headers: { Origin: "https://evil.example.test" },
    });
    expect(other.status()).toBe(403);
    const ours = await page.request.post("/remind", {
      data: body,
      headers: { Origin: APP_ORIGIN },
    });
    expect(ours.status()).toBe(200);
    expect(await ours.json()).toMatchObject({ again: false });
    // And says it takes them.
    const offer = await page.request.get("/remind");
    expect(await offer.json()).toEqual({ available: true });
  });
});

test.describe("in an app's built-in browser", () => {
  test.use({ viewport: PHONE, userAgent: X_ON_IPHONE });

  test("offers a reminder under Google's way out of the app", async ({
    page,
  }) => {
    await page.goto("/login?return_to=%2Fontology%2Fnew");
    const form = remind(page);
    await expect(form).toBeVisible();
    const google = page.getByRole("link", { name: "Continue with Google" });
    expect((await google.boundingBox())!.y).toBeLessThan(
      (await form.boundingBox())!.y,
    );
    await form
      .getByRole("textbox", { name: "Your email" })
      .fill("grace@example.com");
    await form.getByRole("button", { name: "Remind me" }).click();
    await expect(form.getByText(SENT)).toBeVisible();
    expect(await mock.reminders()).toEqual([
      expect.objectContaining({ email: "grace@example.com" }),
    ]);
  });
});

test.describe("on a computer", () => {
  test("asks for none, however narrow its window", async ({ page }) => {
    await page.setViewportSize(PHONE);
    await page.goto("/login");
    await expect(
      page.getByRole("button", { name: "Continue with Google" }),
    ).toBeVisible();
    await expect(remind(page)).toHaveCount(0);
  });
});
