import type { Page } from "@playwright/test";
import { expect, mock, postToWfe, signIn, test } from "./support/mock";

// An emailed invitation sent from Foundry lands here, not on the Helix
// dashboard: the WFE's /invited (the mock's, mock/invited.ts) accepts it and
// opens /invited/complete, which keeps its session out of the URL and opens
// /login/invited. Someone new signs up with a provider carrying the
// invitation; an account that has never signed in may set its first
// password; either lands in the workspace.

/** Signs this browser out from a blank page: a page of the app left open would
 * redirect to sign-in and interrupt the next goto. */
async function forgetSession(page: Page) {
  await page.goto("about:blank");
  await page.context().clearCookies();
}

/** Ada invites `email` to Acme, then leaves this browser signed out. */
async function invite(page: Page, email: string) {
  await signIn(page);
  await postToWfe(page, "/v1/workspaces/ws_acme/members:invite", {
    email,
    role: "WORKSPACE_ROLE_MEMBER",
  });
  await forgetSession(page);
  const sent = (await mock.invitationLinks()).find((i) => i.email === email);
  expect(sent).toBeTruthy();
  return sent!.link;
}

/** The workspaces the signed-in person belongs to. */
const workspaces = async (page: Page) =>
  (
    (await (await page.request.get("/papi/v1/whoami")).json()) as {
      workspaces?: { workspaceId: string }[];
    }
  ).workspaces?.map((w) => w.workspaceId);

test("signs someone new up into the workspace that invited them", async ({
  page,
}) => {
  await page.goto(await invite(page, "grace@example.com"));
  await expect(page).toHaveURL(/\/login\/invited$/);
  await expect(
    page.getByRole("heading", { name: "Join your team on Helix Foundry" }),
  ).toBeVisible();
  await expect(
    page.getByText("You’re invited to the acme workspace"),
  ).toBeVisible();
  // WorkOS takes an invitation only on a provider's sign-in.
  await expect(page.getByRole("form", { name: "Set a password" })).toHaveCount(
    0,
  );
  await page.getByRole("button", { name: "Continue with Google" }).click();
  await page.waitForURL(/\/mock\/authorize\?/);
  await expect(page.getByLabel("Email")).toHaveValue("grace@example.com");
  await page.getByRole("button", { name: "Continue", exact: true }).click();
  await page.waitForURL((url) => !url.pathname.startsWith("/login"));
  // The workspace it names opens, and the parameter leaves the URL.
  await expect(page).not.toHaveURL(/workspace=/);
  expect(await workspaces(page)).toEqual(["ws_acme"]);

  // The link's session was spent: opened again here it has run out.
  await forgetSession(page);
  await page.goto("/login/invited");
  await expect(
    page.getByRole("heading", { name: "That invitation link ran out" }),
  ).toBeVisible();
});

test("lets an invited account that never signed in set its password", async ({
  page,
}) => {
  await mock.configure({ invitedAccounts: true });
  await page.goto(await invite(page, "hedy@example.com"));
  await expect(page).toHaveURL(/\/login\/invited$/);
  const form = page.getByRole("form", { name: "Set a password" });
  await form.getByLabel("Name").fill("Hedy Lamarr");
  await form.getByLabel("Password").fill("short");
  await form.getByRole("button", { name: "Set password and join" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "Password must be at least 10 characters long.",
  );
  await form.getByLabel("Password").fill("frequency-hopping");
  await form.getByRole("button", { name: "Set password and join" }).click();
  await page.waitForURL((url) => !url.pathname.startsWith("/login"));
  expect(await workspaces(page)).toEqual(["ws_acme"]);
});

test("says an invitation that didn't work ran out", async ({ page }) => {
  await page.goto("/invited/complete?workspace=..%2Fx");
  await expect(page).toHaveURL(/\/login\?error=invitation$/);
  await expect(page.getByRole("alert").filter({ hasText: /./ })).toContainText(
    "That invitation link didn’t work.",
  );
  // A sign-in asked to carry an invitation this browser doesn't hold.
  await page.goto("/auth/login?provider=google&invitation=1");
  await expect(page).toHaveURL(/\/login\?error=invitation$/);
});
