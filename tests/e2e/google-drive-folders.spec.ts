import type { Page } from "@playwright/test";
import {
  addData,
  chooseKeyForm,
  expect,
  pickKind,
  signIn,
  test,
} from "./support/mock";

// Google Workspace's Only these Drive folders: links or ids pasted, a
// folder the user can't read refused by name, the files of the folders
// named and those under them read, and an edit that keeps them, or changes
// or turns them off, saying it reads Drive again in full and what that
// takes out or brings in. The mock's Drive holds
// Sales (Deals under it) and Board, and a third of the Docs is in each.

// A sync runs about 2.5 s in the mock, and the page polls every 1.5 s.
const SYNCED = { timeout: 15_000 };
const SALES = "1mockFolderSalesaBcDeFgHiJkLmNoPq";

const key = JSON.stringify({
  type: "service_account",
  project_id: "acme-data",
  private_key_id: "0123456789abcdef9f3a",
  private_key:
    "-----BEGIN PRIVATE KEY-----\nMIIEe2eGoogleKey\n-----END PRIVATE KEY-----\n",
  client_email: "foundry@acme-data.iam.gserviceaccount.com",
});
/** A row of the connection page's Details. */
const detail = (page: Page, label: string) =>
  page
    .locator(".hf-kv-row")
    .filter({ has: page.locator("dt", { hasText: new RegExp(`^${label}$`) }) })
    .locator("dd");

test("reads only the Drive folders named, and keeps them on an edit", async ({
  page,
}) => {
  const patches: unknown[] = [];
  page.on("request", (r) => {
    if (r.method() === "PATCH" && /\/connectors\/conn_\w+$/.test(r.url()))
      patches.push(JSON.parse(r.postData() || "{}"));
  });
  await signIn(page);
  await page.goto("/data/new");
  await pickKind(page, "Google Workspace");
  await chooseKeyForm(addData(page));
  const form = addData(page);
  await form.getByLabel("Service account JSON key").fill(key);
  await form.getByLabel("Acts as").fill("ada@example.com");

  // Off, it reads every file; on, it takes folders' links or ids.
  const only = form.getByRole("checkbox", { name: /Only these Drive folders/ });
  await expect(only).not.toBeChecked();
  await expect(
    form.getByRole("textbox", { name: /^Drive folders/ }),
  ).toHaveCount(0);
  await only.check();
  const folders = form.getByRole("textbox", { name: /^Drive folders/ });
  await folders.fill(
    `https://drive.google.com/drive/folders/${SALES}?usp=sharing\n1deniedXyz`,
  );
  await form.getByRole("button", { name: "Test connection" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "This service account cannot read Drive folder 1deniedXyz as ada@example.com; check its id and that it is shared with them.",
  );
  await folders.fill(
    `https://drive.google.com/drive/u/0/folders/${SALES}\n${SALES}`,
  );
  await form.getByRole("button", { name: "Test connection" }).click();
  await form.getByRole("button", { name: "Connect and sync" }).click();

  await expect(
    page.getByRole("heading", { level: 1, name: "Google Workspace" }),
  ).toBeVisible();
  await expect(detail(page, "Drive folders")).toHaveText(SALES);
  await expect(
    page
      .getByRole("region", { name: "Documents" })
      .getByRole("listitem", { name: "Docs" }),
  ).toContainText("10 documents", SYNCED);

  // An edit keeps the folders; turning them off reads every file again,
  // in full, which the form says before it saves.
  await page.getByRole("button", { name: "Connection actions" }).click();
  await page.getByRole("menuitem", { name: "Edit connection" }).click();
  const edit = page.getByRole("dialog", { name: "Edit Google Workspace" });
  await expect(
    edit.getByRole("textbox", { name: /^Drive folders/ }),
  ).toHaveValue(SALES);
  await expect(edit.getByText(/Saving reads Drive again in full/)).toHaveCount(
    0,
  );
  // Another folder narrows what it reads; none widens it.
  await edit
    .getByRole("textbox", { name: /^Drive folders/ })
    .fill(`${SALES}\n1mockFolderBoardaBcDeFgHiJkLmNoPq`);
  await expect(edit.getByText(/Saving reads Drive again in full/)).toHaveText(
    "Saving reads Drive again in full: files outside the folders, and their documents, leave this connection.",
  );
  await edit
    .getByRole("checkbox", { name: /Only these Drive folders/ })
    .uncheck();
  await expect(edit.getByText(/Saving reads Drive again in full/)).toHaveText(
    "Saving reads Drive again in full: every file that user can open, and its documents, join this connection.",
  );
  await edit.getByRole("button", { name: "Save changes" }).click();
  await expect(
    page.locator(".hf-toast").filter({ hasText: "Connection saved" }),
  ).toBeVisible();
  await expect(detail(page, "Drive folders")).toHaveText("Every folder");
  expect(patches).toEqual([
    {
      config: {
        google: {
          serviceAccountKey: "",
          subject: "ada@example.com",
          eventDays: 90,
        },
        excludedTables: { tables: [] },
      },
    },
  ]);
  await expect(
    page
      .getByRole("region", { name: "Documents" })
      .getByRole("listitem", { name: "Docs" }),
  ).toContainText("14 documents", SYNCED);
});
