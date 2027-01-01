import { createHash } from "node:crypto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { FoundryDocument, FoundryDocumentSet } from "@/shared/wfe";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import type { MockStream } from "../../mock/routes/data-sources";
import { writeConnectorDocuments } from "../../mock/routes/documents";
import { config, db, resetState } from "../../mock/state";
import { transcriptText } from "../../src/shared/transcript";

// A connector's documents in the mock WFE, as the reader release serves
// them and the writer release writes them: a Granola, Slack, Notion, Attio,
// HubSpot or Google Workspace sync fills a set per stream, newest first and capped; those sets and documents are the
// connector's alone; the upload rules, the workspace's list and the set cap
// leave them out; `ids` reads them by id; and deleting the connection
// deletes them.

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
): Promise<MockReply & { body: any }> {
  const url = new URL(path, "http://mock");
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, url.pathname);
    if (!params) continue;
    return (await r.handle({
      method,
      path: url.pathname,
      params,
      query: url.searchParams,
      body,
      principal: { user: db.users.get("usr_ada")!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no mock route for ${method} ${path}`);
}
const refusal = (r: MockReply & { body: any }) => [r.body.code, r.body.message];
const FAILED_PRECONDITION = 9,
  INVALID_ARGUMENT = 3;

const WS = "/v1/workspaces/ws_acme/foundry",
  DOCS = `${WS}/documents`,
  SETS = `${WS}/document-sets`,
  GENERAL = "set_acme_general";
const sha = (text: string) =>
  createHash("sha256").update(Buffer.from(text)).digest("hex");

/** A Granola connection, synced once; the sync takes 3 s. */
async function granola(transcripts = false, name = "Team Granola") {
  const created = await call("POST", `${WS}/connectors`, {
    name,
    config: { granola: { apiKey: "grn_team1234", transcripts } },
  });
  expect(created.status).toBe(200);
  const id: string = created.body.connector.id;
  await sync(id);
  return id;
}
async function sync(connectorId: string) {
  const queued = await call("POST", `${WS}/connectors/${connectorId}:sync`, {});
  expect(queued.status, JSON.stringify(queued.body)).toBe(200);
  vi.setSystemTime(Date.now() + 3000);
}
const sets = async (): Promise<FoundryDocumentSet[]> =>
  (await call("GET", SETS)).body.sets;
const setOf = async (stream: string) =>
  (await sets()).find((s) => s.connector?.stream === stream);
const page = async (
  query: string,
): Promise<{ documents: FoundryDocument[]; nextPageToken: string }> => {
  const r = await call("GET", `${DOCS}?${query}`);
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  return r.body;
};
const byIds = async (ids: string[]) =>
  (await page(ids.map((id) => `ids=${id}`).join("&"))).documents;
const externalIds = (docs: FoundryDocument[]) =>
  docs.map((d) => d.source?.externalId);
const upload = (setId: string, text = "# Minutes\n", token = "tok") =>
  call("POST", DOCS, {
    name: "minutes.md",
    mediaType: "text/markdown",
    sizeBytes: String(Buffer.byteLength(text)),
    sha256: sha(text),
    clientToken: token,
    setId,
  });

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-23T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("a Granola sync's documents", () => {
  it("fills a Notes set with every note, newest at the source first, 50 a page", async () => {
    const connectorId = await granola();
    const notes = await setOf("notes");
    expect(notes).toMatchObject({
      name: "Notes",
      documents: 418,
      connector: {
        connectorId,
        stream: "notes",
        maxDocuments: 1000,
        connectorName: "Team Granola",
      },
    });
    expect(notes!.description).toContain("summary");
    // Transcripts are off: no set for them.
    expect(await setOf("transcripts")).toBeUndefined();
    // A person's set has no connector.
    expect((await sets())[0]).toMatchObject({ id: GENERAL, connector: null });

    const first = await page(`setId=${notes!.id}`);
    expect(first.documents).toHaveLength(50);
    expect(first.nextPageToken).not.toBe("");
    expect(first.documents[0]).toMatchObject({
      name: "Weekly pipeline review",
      mediaType: "text/markdown",
      status: "uploaded",
      setId: notes!.id,
      source: {
        externalId: "not_mock0001",
        version: "1|2026-10-20T16:00:00Z",
        url: "https://notes.granola.ai/d/not_mock0001",
        at: "2026-10-20T15:00:00.000Z",
      },
    });
    const at = first.documents.map((d) => d.source!.at!);
    expect(at).toEqual([...at].sort().reverse());
    const second = await page(
      `setId=${notes!.id}&pageToken=${first.nextPageToken}`,
    );
    expect(second.documents[0]!.source!.at! < at.at(-1)!).toBe(true);
    // The note's text, as Markdown, with its header.
    const text = (
      await call("GET", `${DOCS}/${first.documents[0]!.id}:content`)
    ).body.text;
    expect(text).toMatch(
      /^# Weekly pipeline review\n\nDate: 2026-10-20 15:00 UTC\nAttendees: Ada Lovelace <ada@example\.com>, Alan Turing <alan@example\.com>\nNote id: not_mock0001\n\n## Summary\n/,
    );
  });

  it("lists up to 200 a page when asked, and refuses any other size", async () => {
    await granola();
    const set = `setId=${(await setOf("notes"))!.id}`;
    const first = await page(`${set}&pageSize=200`);
    expect(first.documents).toHaveLength(200);
    const rest = await page(
      `${set}&pageSize=200&pageToken=${first.nextPageToken}`,
    );
    expect(rest.documents).toHaveLength(200);
    const last = await page(
      `${set}&pageSize=200&pageToken=${rest.nextPageToken}`,
    );
    expect(last).toMatchObject({ nextPageToken: "" });
    expect(last.documents).toHaveLength(18);
    expect((await page(`${set}&pageSize=0`)).documents).toHaveLength(50);
    for (const size of ["-1", "201", "1.5", "many"])
      expect(
        (await call("GET", `${DOCS}?${set}&pageSize=${size}`)).status,
        size,
      ).toBe(400);
    expect(
      (await call("GET", `${DOCS}?ids=d1&pageSize=50`)).status,
      "ids and a size",
    ).toBe(400);
  });

  it("adds a Transcripts set when they are turned on, and empties it when they are off", async () => {
    const connectorId = await granola(true);
    const transcripts = await setOf("transcripts");
    expect(transcripts).toMatchObject({ name: "Transcripts", documents: 418 });
    const [newest] = (await page(`setId=${transcripts!.id}`)).documents;
    expect(newest).toMatchObject({ mediaType: "text/plain" });
    expect(
      (await call("GET", `${DOCS}/${newest!.id}:content`)).body.text,
    ).toContain("\nAda Lovelace: Let's start with weekly pipeline review.\n");
    // The connection's settings say so, and come back without the key.
    const read = await call("GET", `${WS}/connectors/${connectorId}`);
    expect(read.body.connector.config).toEqual({
      granola: { apiKey: "", transcripts: true },
    });

    // Turned off: the next sync (queued by the change) empties the set and
    // keeps it, with the same id.
    const changed = await call("PATCH", `${WS}/connectors/${connectorId}`, {
      config: { granola: { transcripts: false } },
    });
    expect(changed.body.connector.config.granola.transcripts).toBe(false);
    vi.setSystemTime(Date.now() + 3000);
    expect(await setOf("transcripts")).toMatchObject({
      id: transcripts!.id,
      documents: 0,
      connector: { overCap: "0" },
    });
    expect((await setOf("notes"))!.documents).toBe(418);
    expect((await byIds([newest!.id]))[0]!.status).toBe("deleted");
  });

  it("keeps the newest documentsPerStream, and replaces an edited note on each sync", async () => {
    Object.assign(config, { documentsPerStream: 5 });
    const connectorId = await granola();
    const notes = (await setOf("notes"))!;
    expect(notes.documents).toBe(5);
    expect(notes.connector!.maxDocuments).toBe(5);
    expect(notes.connector!.overCap).toBe("413");
    const before = (await page(`setId=${notes.id}`)).documents;
    expect(externalIds(before)).toEqual([
      "not_mock0001",
      "not_mock0002",
      "not_mock0003",
      "not_mock0004",
      "not_mock0005",
    ]);
    expect(before[2]!.name).toBe("Pricing review (edited)");

    // Its title says it is edited at the source: the next sync reads a new
    // version and new text, a new document in its place. The rest are kept.
    await sync(connectorId);
    const after = (await page(`setId=${notes.id}`)).documents;
    expect(externalIds(after)).toEqual(externalIds(before));
    expect(after.map((d) => d.id)).toEqual(
      before.map((d, i) => (i === 2 ? after[2]!.id : d.id)),
    );
    expect(after[2]!.id).not.toBe(before[2]!.id);
    expect(after[2]!.source!.version).not.toBe(before[2]!.source!.version);
    expect((await byIds([before[2]!.id]))[0]).toMatchObject({
      status: "deleted",
      source: { externalId: "not_mock0003" },
    });

    // A lower cap removes the oldest; a higher one brings them back as new
    // documents.
    Object.assign(config, { documentsPerStream: 2 });
    await sync(connectorId);
    expect(externalIds((await page(`setId=${notes.id}`)).documents)).toEqual([
      "not_mock0001",
      "not_mock0002",
    ]);
    expect((await byIds([before[4]!.id]))[0]!.status).toBe("deleted");
    Object.assign(config, { documentsPerStream: 3 });
    await sync(connectorId);
    const again = (await page(`setId=${notes.id}`)).documents;
    expect(again).toHaveLength(3);
    expect(again[2]!.id).not.toBe(before[2]!.id);
  });

  it("keeps the same version, changes a new version of the same text in place, and counts an id once", async () => {
    const stream: MockStream = {
      name: "notes",
      table: "notes",
      title: "Notes",
      description: "",
      mediaType: "text/markdown",
    };
    const doc = (externalId: string, version: string, text = externalId) => ({
      externalId,
      version,
      at: "2026-10-01T00:00:00.000Z",
      title: `Note ${externalId}`,
      url: "https://notes.granola.ai/d/" + externalId,
      text,
    });
    const write = (...documents: ReturnType<typeof doc>[]) =>
      writeConnectorDocuments("ws_acme", "conn_x", [{ stream, documents }]);
    write(doc("a", "1"), doc("b", "1"));
    const setId = (await setOf("notes"))!.id;
    const first = (await page(`setId=${setId}`)).documents;
    // The same version is kept as it is; a new one with the same text takes
    // the new version, name and URL; an id offered again counts once; a URL
    // that isn't https is none.
    write(
      { ...doc("a", "1"), title: "Ignored" },
      { ...doc("b", "2"), title: "Renamed", url: "http://notes/b" },
      doc("b", "3", "other text"),
    );
    const next = (await page(`setId=${setId}`)).documents;
    expect(next.map((d) => d.id).sort()).toEqual(first.map((d) => d.id).sort());
    const b = next.find((d) => d.source!.externalId === "b")!;
    expect(b).toMatchObject({
      name: "Renamed",
      source: { version: "2", url: "" },
    });
    expect(next.find((d) => d.source!.externalId === "a")!.name).toBe("Note a");
    // A stream that was never on makes no set.
    writeConnectorDocuments("ws_acme", "conn_x", [
      { stream: { ...stream, name: "transcripts" }, documents: null },
    ]);
    expect(await setOf("transcripts")).toBeUndefined();
  });
});

/** A connection of any kind, synced once; the sync takes 3 s. */
async function connect(name: string, config: unknown) {
  const created = await call("POST", `${WS}/connectors`, { name, config });
  expect(created.status, JSON.stringify(created.body)).toBe(200);
  const id: string = created.body.connector.id;
  await sync(id);
  return id;
}
const googleKey = JSON.stringify({
  type: "service_account",
  private_key_id: "0123456789abcdef9f3a",
  private_key:
    "-----BEGIN PRIVATE KEY-----\nMIIEmock\n-----END PRIVATE KEY-----\n",
  client_email: "foundry@acme-data.iam.gserviceaccount.com",
});

describe("Slack's, Notion's, Attio's, HubSpot's and Google Workspace's documents", () => {
  it("fills Slack's Conversations with a document per channel and day, newest first", async () => {
    const connectorId = await connect("Acme Slack", {
      slack: { botToken: "xoxb-1-team1234" },
    });
    const conversations = await setOf("conversations");
    // The 90 days before the sync's, two of every three in each of five
    // channels, private #leadership among them: the app isn't in #random.
    expect(conversations).toMatchObject({
      name: "Conversations",
      documents: 300,
      connector: {
        connectorId,
        stream: "conversations",
        maxDocuments: 1000,
        connectorName: "Acme Slack",
      },
    });
    expect(conversations!.description).toContain(
      "Replies show only here, so replies to a thread started before the kept days are left out",
    );
    const first = await page(`setId=${conversations!.id}`);
    expect(first.documents).toHaveLength(50);
    expect(first.nextPageToken).not.toBe("");
    const [newest, next] = first.documents;
    // A day's time is its latest activity: here its thread's reply, after
    // its last message.
    expect(newest).toMatchObject({
      name: "#sales, 2026-10-22",
      mediaType: "text/markdown",
      source: {
        externalId: "C0MOCKSAL:2026-10-22",
        url: "https://app.slack.com/client/T0MOCKACME/C0MOCKSAL",
        at: "2026-10-22T16:24:00.000Z",
      },
    });
    // And its last message where no reply is later: here private
    // #leadership's, whose days are documents as the others' are.
    expect(next).toMatchObject({
      name: "#leadership, 2026-10-22",
      source: {
        externalId: "C0MOCKLDR:2026-10-22",
        at: "2026-10-22T14:47:00.000Z",
      },
    });
    // The version is "2|", 40 hex digits of a hash of its messages and 16
    // of the names they show.
    expect(newest!.source!.version).toMatch(/^2\|[0-9a-f]{40}\|[0-9a-f]{16}$/);
    const at = first.documents.map((d) => d.source!.at!);
    expect(at).toEqual([...at].sort().reverse());
    expect(first.documents.some((d) => d.name!.startsWith("#random"))).toBe(
      false,
    );
    // Each message after a blank line, its thread's replies listed under it.
    const text = (await call("GET", `${DOCS}/${newest!.id}:content`)).body.text;
    expect(text).toBe(
      [
        "# #sales, 2026-10-22",
        "",
        "Channel: #sales (C0MOCKSAL)",
        "",
        "**Alan Turing** 09:12: Closed the Hooli expansion: 25 more seats from November.",
        "  - **Hedy Lamarr** 16:24: Noted, thanks for the heads-up.",
        "",
        "**Margaret Hamilton** 14:08: Initech asked for a revised quote for 40 seats.",
        "",
      ].join("\n"),
    );
    // A day's messages are the same at the next sync: nothing changes.
    await sync(connectorId);
    expect((await page(`setId=${conversations!.id}`)).documents).toEqual(
      first.documents,
    );
  });

  it("keeps fewer days for a shorter history and the newest documentsPerStream", async () => {
    await connect("Week", {
      slack: { botToken: "xoxb-1-week1234", historyDays: 7 },
    });
    // The 7 days before the sync's.
    const week = (await setOf("conversations"))!;
    expect(week.documents).toBe(23);
    const days = (await page(`setId=${week.id}`)).documents.map((d) =>
      d.name!.slice(-10),
    );
    expect(days.at(-1)).toBe("2026-10-16");
    Object.assign(config, { documentsPerStream: 30 });
    await connect("Capped", { notion: { token: "ntn_team1234" } });
    expect(await setOf("pages")).toMatchObject({
      documents: 30,
      connector: { maxDocuments: 30 },
    });
  });

  it("writes no Slack document without channels:history, and none from an app in no channel", async () => {
    await connect("No history", { slack: { botToken: "xoxb-1-noscope1" } });
    expect(await setOf("conversations")).toBeUndefined();
    await connect("Lonely", { slack: { botToken: "xoxb-1-lonely1" } });
    expect(await setOf("conversations")).toMatchObject({
      name: "Conversations",
      documents: 0,
      connector: { connectorName: "Lonely" },
    });
  });

  it("fills Notion's Pages with each page that has a body", async () => {
    const connectorId = await connect("Acme Notion", {
      notion: { token: "ntn_nousers1234" },
    });
    const pages = await setOf("pages");
    // A secret that can't read users still reads the pages.
    expect(pages).toMatchObject({
      name: "Pages",
      documents: 60,
      connector: { connectorId, stream: "pages" },
    });
    expect(pages!.description).toBe(
      "Each Notion page shared with the integration, database rows included, as Markdown: its title and " +
        "page id, then the page's content as Notion exports it.",
    );
    const [newest] = (await page(`setId=${pages!.id}`)).documents;
    const id = "2a1f0001-6c3b-4d2e-9f1a-7b8c9d0e1f2a";
    expect(newest).toMatchObject({
      name: "Onboarding playbook",
      mediaType: "text/markdown",
      source: {
        externalId: id,
        url: `https://www.notion.so/Onboarding-playbook-${id.replaceAll("-", "")}`,
        at: "2026-10-27T14:05:00.000Z",
      },
    });
    // "2|", its last edit and the week of its re-read, offset by its id.
    const week = 7 * 24 * 3600,
      offset = Number(
        createHash("sha256").update(id).digest().readBigUInt64BE() %
          BigInt(week),
      ),
      reread = (at: number) =>
        Math.floor((Math.floor(at / 1000) + offset) / week);
    expect(newest!.source!.version).toBe(
      `2|2026-10-27T14:05:00Z|${reread(Date.now())}`,
    );
    // Its title and id, then its body: its last edit is no line of it.
    expect(
      (await call("GET", `${DOCS}/${newest!.id}:content`)).body.text,
    ).toMatch(
      new RegExp(
        `^# Onboarding playbook\\n\\nPage id: ${id}\\n\\n## Overview\\n`,
      ),
    );
    // A week on, each page is read again; unchanged, it keeps its document.
    vi.setSystemTime(Date.now() + week * 1000);
    await sync(connectorId);
    const [again] = (await page(`setId=${pages!.id}`)).documents;
    expect(again).toMatchObject({
      id: newest!.id,
      source: { version: `2|2026-10-27T14:05:00Z|${reread(Date.now())}` },
    });
    expect(again!.source!.version).not.toBe(newest!.source!.version);
  });

  it("keeps Notion's Pages to the chosen databases' rows under database rows only, and every page again once it's off", async () => {
    const token = "ntn_rows1234";
    const connectorId = await connect("Acme Notion", {
      notion: {
        token,
        tables: ["pages", "customer_accounts"],
        pages: "NOTION_PAGES_DATABASE_ROWS",
      },
    });
    const pages = await setOf("pages");
    // Customer Accounts' 38 rows, none of Projects' or the free pages.
    expect(pages).toMatchObject({ name: "Pages", documents: 38 });
    expect(pages!.description).toBe(
      "Each row of the Notion databases the connection syncs, as Markdown: its title and page id, then the " +
        "row's page content as Notion exports it. Pages outside those databases are not read.",
    );
    const docs = (await page(`setId=${pages!.id}`)).documents;
    expect(docs.map((d) => d.name)).toContain("Globex");
    expect(
      externalIds(docs).every((id) => /^1b7e00(0\d|1\d|2\d|3\d)-/.test(id!)),
    ).toBe(true);
    // Every page again: the settings change syncs in full, and the set says
    // so.
    const patched = await call("PATCH", `${WS}/connectors/${connectorId}`, {
      config: {
        notion: { token: "", tables: [], pages: "NOTION_PAGES_UNSPECIFIED" },
      },
    });
    expect(patched.status, JSON.stringify(patched.body)).toBe(200);
    vi.setSystemTime(Date.now() + 3000);
    const every = await setOf("pages");
    expect(every).toMatchObject({ id: pages!.id, documents: 60 });
    expect(every!.description).toMatch(/^Each Notion page shared with/);
  });

  it("writes no Notion page once the choice leaves out the pages table, and empties its set", async () => {
    await connect("Tables only", {
      notion: {
        token: "ntn_tables1234",
        tables: ["users", "customer_accounts"],
      },
    });
    expect(await setOf("pages")).toBeUndefined();
    const connectorId = await connect("Acme Notion", {
      notion: { token: "ntn_every1234" },
    });
    const pages = await setOf("pages");
    expect(pages).toMatchObject({ documents: 60 });
    const patched = await call("PATCH", `${WS}/connectors/${connectorId}`, {
      config: {
        notion: {
          token: "",
          tables: ["users", "customer_accounts"],
          pages: "NOTION_PAGES_UNSPECIFIED",
        },
      },
    });
    expect(patched.status, JSON.stringify(patched.body)).toBe(200);
    vi.setSystemTime(Date.now() + 3000);
    expect(await setOf("pages")).toMatchObject({ id: pages!.id, documents: 0 });
  });

  it("fills Attio's Notes with each note that has a body, and none without note:read", async () => {
    const token = (word = "") => word + "n".repeat(60 - word.length) + "4f2a";
    const connectorId = await connect("Acme CRM", {
      attio: { apiKey: token() },
    });
    const notes = await setOf("notes");
    // 24 notes, the oldest with no body.
    expect(notes).toMatchObject({
      name: "Notes",
      documents: 23,
      connector: { connectorId, stream: "notes", connectorName: "Acme CRM" },
    });
    expect(notes!.description).toMatch(
      /^Notes written in Attio on its records/,
    );
    const docs = (await page(`setId=${notes!.id}`)).documents;
    const [newest] = docs;
    const id = "a0be0001-5e6f-4a7b-8c9d-0e1f2a3b4c5d";
    expect(newest).toMatchObject({
      name: "Discovery call",
      mediaType: "text/markdown",
      source: {
        externalId: id,
        url: "https://app.attio.com/acme/person/a7710001-5e6f-4a7b-8c9d-0e1f2a3b4c5d",
        at: "2026-10-21T09:30:00.000Z",
      },
    });
    // Its title, then its body as Attio writes it.
    const text: string = (await call("GET", `${DOCS}/${newest!.id}:content`))
      .body.text;
    const heading = "# Discovery call\n\n";
    expect(text.startsWith(heading + "## Context\n\n- Grace Hopper")).toBe(
      true,
    );
    // "1|" and 32 hex digits of a hash of the title and the body: Attio
    // dates no edit of a note.
    expect(newest!.source!.version).toBe(
      `1|${sha(`Discovery call\0${text.slice(heading.length)}`).slice(0, 32)}`,
    );
    // A note without a title is an untitled one.
    expect(docs[4]).toMatchObject({
      name: "Untitled note",
      source: {
        url: "https://app.attio.com/acme/company/c0a10005-5e6f-4a7b-8c9d-0e1f2a3b4c5d",
      },
    });
    // Unchanged at the source, a note keeps its document at the next sync.
    await sync(connectorId);
    expect((await page(`setId=${notes!.id}`)).documents).toEqual(docs);

    await connect("No notes", { attio: { apiKey: token("noscope") } });
    expect(
      (await sets()).filter((s) => s.connector?.connectorName === "No notes"),
    ).toEqual([]);
  });

  it("fills HubSpot's Notes, Emails, Calls and Meetings with each activity that has a body, and no Emails without its scope", async () => {
    const token = (word = "") =>
      ["pat", "eu1", word + "n".repeat(32 - word.length) + "4f2a"].join("-");
    const connectorId = await connect("Acme HubSpot", {
      hubspot: { apiKey: token() },
    });
    const counts = Object.fromEntries(
      (await sets())
        .filter((s) => s.connector?.connectorId === connectorId)
        .map((s) => [s.connector!.stream, `${s.name} ${s.documents}`]),
    );
    // Three notes, the oldest with no body.
    expect(counts).toEqual({
      notes: "Notes 2",
      emails: "Emails 2",
      calls: "Calls 1",
      meetings: "Meetings 1",
    });
    expect((await setOf("emails"))!.description).toMatch(
      /^Emails logged in HubSpot, one document each/,
    );
    const [meeting] = (await page(`setId=${(await setOf("meetings"))!.id}`))
      .documents;
    // It links the first record it is on, a contact before a company.
    expect(meeting).toMatchObject({
      name: "Globex QBR",
      mediaType: "text/markdown",
      source: {
        externalId: "701",
        url: "https://app.hubspot.com/contacts/4242/record/0-1/101",
        at: "2026-10-20T15:00:00.000Z",
      },
    });
    const text: string = (await call("GET", `${DOCS}/${meeting!.id}:content`))
      .body.text;
    expect(text).toBe(
      "# Globex QBR\n\n" +
        "- When: 2026-10-20 15:00 UTC\n" +
        "- Owner: Ada Lovelace\n" +
        "- Start: 2026-10-20 15:00 UTC\n" +
        "- End: 2026-10-20 15:45 UTC\n" +
        "- Location: Zoom\n" +
        "- Outcome: Completed\n" +
        "- Contacts: [Ada Lovelace](https://app.hubspot.com/contacts/4242/record/0-1/101)\n" +
        "- Companies: [Globex](https://app.hubspot.com/contacts/4242/record/0-2/201)\n" +
        "- Deals: [Globex renewal](https://app.hubspot.com/contacts/4242/record/0-3/301)\n" +
        "\nUsage is up 40% this quarter.\n\n## Internal notes\n\nThey want SSO before the renewal.\n",
    );
    // "1|" and 32 hex digits of a hash of the text: anything it shows
    // changes it.
    expect(meeting!.source!.version).toBe(`1|${sha(text).slice(0, 32)}`);

    await connect("No emails", { hubspot: { apiKey: token("noscope") } });
    expect(
      (await sets())
        .filter((s) => s.connector?.connectorName === "No emails")
        .map((s) => s.connector!.stream)
        .sort(),
    ).toEqual(["calls", "meetings", "notes"]);
  });

  it("fills Atlassian's Pages with each Confluence page of the spaces read, and none without Confluence", async () => {
    const atlassian = (extra: object) => ({
      atlassian: {
        siteUrl: "acme",
        email: "ada@acme.com",
        apiToken: "ATATT3x-token-4f2a",
        jira: true,
        confluence: true,
        ...extra,
      },
    });
    const connectorId = await connect(
      "Acme wiki",
      atlassian({ spaceKeys: ["DOCS"] }),
    );
    const pages = await setOf("pages");
    // 40 pages over three spaces: DOCS holds every third, 14 of them.
    expect(pages).toMatchObject({
      name: "Pages",
      documents: 14,
      connector: { connectorId, stream: "pages", connectorName: "Acme wiki" },
    });
    expect(pages!.description).toMatch(/^Each current Confluence page/);
    const docs = (await page(`setId=${pages!.id}`)).documents;
    expect(docs[0]).toMatchObject({
      name: "Runbook 1",
      mediaType: "text/markdown",
      source: {
        externalId: "98000",
        version: "3|1",
        url: "https://acme.atlassian.net/wiki/spaces/DOCS/pages/98000",
        at: "2026-10-28T09:00:00.000Z",
      },
    });
    const text: string = (await call("GET", `${DOCS}/${docs[0]!.id}:content`))
      .body.text;
    expect(text.startsWith("# Runbook 1\n\n## Overview\n\n")).toBe(true);
    // Unchanged at the source, a page keeps its document at the next sync.
    await sync(connectorId);
    expect((await page(`setId=${pages!.id}`)).documents).toEqual(docs);

    await connect("Jira only", atlassian({ confluence: false }));
    await connect(
      "No wiki",
      atlassian({ apiToken: "ATATT3x-noconfluence-4f2a" }),
    );
    expect(
      (await sets()).filter((s) =>
        ["Jira only", "No wiki"].includes(s.connector?.connectorName || ""),
      ),
    ).toEqual([]);
  });

  it("fills Google Workspace's Docs with each Google Doc the user can open", async () => {
    const connectorId = await connect("Acme Drive", {
      google: {
        serviceAccountKey: googleKey,
        subject: "ada.member@example.com",
      },
    });
    const docs = await setOf("docs");
    // A subject who is no admin still reads Drive.
    expect(docs).toMatchObject({
      name: "Docs",
      documents: 14,
      connector: { connectorId, stream: "docs" },
    });
    expect(docs!.description).toContain(
      "can open and download in Drive, as Markdown",
    );
    const [newest] = (await page(`setId=${docs!.id}`)).documents;
    const id = "1mockDoc0001aBcDeFgHiJkLmNoPq",
      url = `https://docs.google.com/document/d/${id}/edit?usp=drivesdk`;
    expect(newest).toMatchObject({
      name: "Q4 planning",
      source: {
        externalId: id,
        // Its modified time, Drive's version and a hash of its name, owner
        // and link.
        version: `1|2026-10-27T16:20:00.000Z|40|${sha(`Q4 planning\0ada@example.com\0${url}`).slice(0, 16)}`,
        url,
      },
    });
    expect(
      (await call("GET", `${DOCS}/${newest!.id}:content`)).body.text,
    ).toMatch(
      new RegExp(
        `^# Q4 planning\\n\\nOwner: ada@example\\.com\\nLast modified: 2026-10-27 16:20 UTC\\nFile id: ${id}\\n\\n## Summary\\n`,
      ),
    );
  });

  it("keeps Google Workspace's documents to the Drive folders read and those under them", async () => {
    // How many documents each stream of a connection holds.
    const held = async (connection: string) => {
      const all = (await sets()).filter(
        (s) => s.connector?.connectorName === connection,
      );
      return ["docs", "transcripts", "pdfs"].map(
        (stream) =>
          all.find((s) => s.connector?.stream === stream)?.documents || 0,
      );
    };
    const scoped = (name: string, folderIds: string[]) =>
      connect(name, {
        google: {
          serviceAccountKey: googleKey,
          subject: "ada@example.com",
          driveFolders: { folderIds },
        },
      });
    // Sales holds a third of the Docs and Deals, under it, another third
    // and the transcripts; the PDFs are in the shared drive Legal.
    await scoped("Sales Drive", ["1mockFolderSalesaBcDeFgHiJkLmNoPq"]);
    expect(await held("Sales Drive")).toEqual([10, 4, 0]);
    await scoped("Legal Drive", ["0AmockDriveLegalUk9PVA"]);
    expect(await held("Legal Drive")).toEqual([0, 0, 3]);
    // A folder Drive has nothing in reads nothing, never everything.
    await scoped("Empty Drive", ["1mockEmptyFolder"]);
    expect(await held("Empty Drive")).toEqual([0, 0, 0]);
  });

  it("keeps each Drive folder's PDFs in a set of their own when asked, and in one again when not", async () => {
    const SALES = "1mockFolderSalesaBcDeFgHiJkLmNoPq",
      LEGAL = "0AmockDriveLegalUk9PVA";
    const google = (folderIds: string[], pdfSetPerFolder?: boolean) => ({
      google: {
        serviceAccountKey: googleKey,
        subject: "ada@example.com",
        driveFolders: { folderIds, pdfSetPerFolder },
      },
    });
    // The connection's PDF sets, by name, with how many PDFs each holds.
    const pdfSets = async () =>
      Object.fromEntries(
        (await sets())
          .filter((s) => s.connector?.stream?.startsWith("pdfs"))
          .map((s) => [s.name, s.documents]),
      );
    const id = await connect("Acme Drive", google([SALES, LEGAL]));
    expect(await pdfSets()).toEqual({ PDFs: 3 });
    const update = async (folderIds: string[], perFolder?: boolean) => {
      const patched = await call("PATCH", `${WS}/connectors/${id}`, {
        config: google(folderIds, perFolder),
      });
      expect(patched.status, JSON.stringify(patched.body)).toBe(200);
      vi.setSystemTime(Date.now() + 3000);
      return patched.body.connector.config.google.driveFolders;
    };
    // On, the one set empties and stays, for the versions that name it.
    expect(await update([SALES, LEGAL], true)).toEqual({
      folderIds: [SALES, LEGAL],
      pdfSetPerFolder: true,
    });
    expect(await pdfSets()).toEqual({
      PDFs: 0,
      "PDFs in Sales": 0,
      "PDFs in Legal": 3,
    });
    // A client that doesn't know the choice keeps it; a folder no longer
    // named empties its set, and a folder of no known name goes by its id.
    expect(await update([SALES, "1mockEmptyFolder"])).toMatchObject({
      pdfSetPerFolder: true,
    });
    expect(await pdfSets()).toEqual({
      PDFs: 0,
      "PDFs in Sales": 0,
      "PDFs in Legal": 0,
      "PDFs in folder …Folder": 0,
    });
    expect(await update([SALES, LEGAL], false)).toEqual({
      folderIds: [SALES, LEGAL],
    });
    expect(await pdfSets()).toMatchObject({ PDFs: 3, "PDFs in Legal": 0 });
  });

  it("fills Google Workspace's Transcripts with each .vtt file in Drive, read as its turns", async () => {
    const connectorId = await connect("Acme Drive", {
      google: { serviceAccountKey: googleKey, subject: "ada@example.com" },
    });
    const transcripts = await setOf("transcripts");
    expect(transcripts).toMatchObject({
      name: "Transcripts",
      documents: 4,
      connector: { connectorId, stream: "transcripts" },
    });
    expect(transcripts!.description).toContain("WebVTT transcript (.vtt file)");
    const [newest] = (await page(`setId=${transcripts!.id}`)).documents;
    expect(newest).toMatchObject({
      name: "Globex renewal call.vtt",
      mediaType: "text/vtt",
    });
    // :content is the file as stored, a WebVTT file with google.go's note;
    // ontologies read it as its turns.
    const { text } = (await call("GET", `${DOCS}/${newest!.id}:content`)).body;
    expect(text).toMatch(
      /^WEBVTT\n\nNOTE\nGlobex renewal call\.vtt\nOwner: ada@example\.com\nLast modified: 2026-11-06 15:00 UTC\nFile id: 1mockVtt0001\w+\n\n1\n/,
    );
    expect(transcriptText(text)).toBe(
      [
        "Globex renewal call.vtt",
        "Owner: ada@example.com",
        "Last modified: 2026-11-06 15:00 UTC",
        "File id: 1mockVtt0001aBcDeFgHiJkLmNoPq",
        "",
        "[00:00:02] Ada Lovelace: Globex wants a three year renewal starting in January.",
        "[00:00:09] Grace Hopper: They asked for the same discount Initech has.",
        "[00:00:16] Ada Lovelace: I'll send Globex the order form today.",
        "",
      ].join("\n"),
    );
  });
});

describe("Google Workspace's PDFs", () => {
  // The files themselves, read as an uploaded PDF is once the sync writes
  // them: its text a page at a time, or why it can't be read.
  it("keeps each PDF the user may download, read by the document worker", async () => {
    const connectorId = await connect("Acme Drive", {
      google: { serviceAccountKey: googleKey, subject: "ada@example.com" },
    });
    const pdfs = await setOf("pdfs");
    // The board pack, which its owner keeps viewers from downloading, is left out.
    expect(pdfs).toMatchObject({
      name: "PDFs",
      documents: 3,
      connector: { connectorId, stream: "pdfs" },
    });
    expect(pdfs!.description).toContain("as the file itself");
    const first = (await page(`setId=${pdfs!.id}`)).documents;
    const named = (docs: FoundryDocument[], name: string) =>
      docs.find((d) => d.name === name)!;
    expect(first.map((d) => d.name).sort()).toEqual([
      "Globex order form.pdf",
      "Pricing terms (edited).pdf",
      "Signed MSA (scan).pdf",
    ]);
    const form = named(first, "Globex order form.pdf"),
      scan = named(first, "Signed MSA (scan).pdf"),
      edited = named(first, "Pricing terms (edited).pdf");
    expect(form).toMatchObject({
      mediaType: "application/pdf",
      read: {
        kind: "FOUNDRY_READ_KIND_PDF",
        state: "FOUNDRY_FILE_READ_STATE_READING",
      },
    });
    // Its bytes are the file; it has no text until it is read.
    const bytes = await call("GET", `${DOCS}/${form.id}:bytes`);
    expect(
      Buffer.from(bytes.body.data, "base64").subarray(0, 5).toString(),
    ).toBe("%PDF-");
    expect((await call("GET", `${DOCS}/${form.id}:content`)).status).not.toBe(
      200,
    );

    vi.setSystemTime(Date.now() + 2000);
    await vi.waitFor(async () => {
      const [f, s] = await byIds([form.id, scan.id]);
      expect(f!.read?.state).toBe("FOUNDRY_FILE_READ_STATE_READY");
      expect(s!.read?.state).toBe("FOUNDRY_FILE_READ_STATE_FAILED");
    });
    const [read, failed] = await byIds([form.id, scan.id]);
    expect(read!.read).toMatchObject({ pages: 2 });
    expect(failed!.read).toMatchObject({
      error: { code: "unsupported", message: "Scanned PDF: no text to read" },
    });
    expect(
      (await call("GET", `${DOCS}/${form.id}:content`)).body.text,
    ).toContain("Customer: Globex");

    // Edited at the source: a new document, read again; the rest stay as read.
    await sync(connectorId);
    const second = (await page(`setId=${pdfs!.id}`)).documents;
    const again = named(second, "Pricing terms (edited).pdf");
    expect(again.id).not.toBe(edited.id);
    expect(again.read?.state).toBe("FOUNDRY_FILE_READ_STATE_READING");
    expect(named(second, "Globex order form.pdf")).toMatchObject({
      id: form.id,
      read: { state: "FOUNDRY_FILE_READ_STATE_READY" },
    });
    const [old] = await byIds([edited.id]);
    expect(old).toMatchObject({ status: "deleted", read: null });
  });

  it("forgets a PDF's read when its connection is deleted mid-read", async () => {
    const connectorId = await connect("Acme Drive", {
      google: { serviceAccountKey: googleKey, subject: "ada@example.com" },
    });
    const pdfs = await setOf("pdfs");
    const ids = (await page(`setId=${pdfs!.id}`)).documents.map((d) => d.id);
    expect(
      (await call("DELETE", `${WS}/connectors/${connectorId}`)).status,
    ).toBe(200);
    // The reads started by the sync end after the delete, and the read time
    // passes: none comes back.
    await new Promise((r) => setTimeout(r, 200));
    vi.setSystemTime(Date.now() + 5000);
    expect(await setOf("pdfs")).toBeUndefined();
    for (const d of await byIds(ids))
      expect(d).toMatchObject({ status: "deleted", read: null });
  });

  it("drafts from a PDFs set only once one of its PDFs has text", async () => {
    await connect("Acme Drive", {
      google: { serviceAccountKey: googleKey, subject: "ada@example.com" },
    });
    const pdfs = await setOf("pdfs");
    const generate = () =>
      call("POST", `${WS}/ontologies/ont_acme_contracts:generate`, {
        noConnectors: true,
        documentSetIds: [pdfs!.id],
      });
    // Its PDFs are still being read: the WFE refuses, saying what it needs.
    const early = await generate();
    expect(refusal(early)).toEqual([
      FAILED_PRECONDITION,
      expect.stringContaining("a PDF whose text has been read"),
    ]);
    vi.setSystemTime(Date.now() + 2000);
    await vi.waitFor(async () => expect((await generate()).status).toBe(200));
  });
});

describe("a connector's sets and documents", () => {
  it("are the connector's: a person's changes are refused with where to make them", async () => {
    await granola();
    const notes = (await setOf("notes"))!;
    const [note] = (await page(`setId=${notes.id}`)).documents;
    const mine = await upload(GENERAL);
    expect(mine.status).toBe(200);
    const set =
        "this set belongs to the Team Granola connection; change its settings there",
      doc =
        "this document belongs to the Team Granola connection; change its settings there";
    const refused: [string, Promise<MockReply & { body: any }>, string][] = [
      ["upload into", upload(notes.id, "# Other\n", "tok-2"), set],
      [
        "move an upload into",
        call("POST", `${DOCS}/${mine.body.document.id}:move`, {
          setId: notes.id,
        }),
        set,
      ],
      ["rename", call("PATCH", `${SETS}/${notes.id}`, { name: "Mine" }), set],
      [
        "describe",
        call("PATCH", `${SETS}/${notes.id}`, { description: "Mine" }),
        set,
      ],
      ["delete", call("DELETE", `${SETS}/${notes.id}`), set],
      [
        "move a note out",
        call("POST", `${DOCS}/${note!.id}:move`, { setId: GENERAL }),
        doc,
      ],
      [
        "rename a note",
        call("PATCH", `${DOCS}/${note!.id}`, { name: "Mine.md" }),
        doc,
      ],
      ["delete a note", call("DELETE", `${DOCS}/${note!.id}`), doc],
    ];
    for (const [what, reply, message] of refused)
      expect(refusal(await reply), what).toEqual([
        FAILED_PRECONDITION,
        message,
      ]);
    // Nothing changed.
    expect(await setOf("notes")).toMatchObject({
      name: "Notes",
      description: notes.description,
      documents: 418,
    });
    expect((await byIds([note!.id]))[0]).toMatchObject({
      name: note!.name,
      setId: notes.id,
      status: "uploaded",
    });
  });

  it("take no place among the uploads, the 20 sets or their names", async () => {
    await granola();
    const notes = (await setOf("notes"))!;
    const [note] = (await page(`setId=${notes.id}`)).documents;
    // 418 notes, and an upload of a note's very bytes is a new upload.
    const text = (await call("GET", `${DOCS}/${note!.id}:content`)).body.text;
    const same = await upload(GENERAL, text);
    expect(same.status).toBe(200);
    expect(same.body).toMatchObject({ existing: false });
    expect(same.body.document.id).not.toBe(note!.id);
    // The workspace's list is its uploads.
    expect((await page("")).documents.map((d) => d.id)).toEqual([
      same.body.document.id,
    ]);
    // A set may take the name Notes, and 19 more sets fit beside General.
    expect((await call("POST", SETS, { name: "notes" })).status).toBe(200);
    for (let i = 0; i < 18; i++)
      expect((await call("POST", SETS, { name: `Set ${i}` })).status).toBe(200);
    expect(refusal(await call("POST", SETS, { name: "One more" }))).toEqual([
      FAILED_PRECONDITION,
      "a workspace holds up to 20 document sets; delete an empty one first",
    ]);
  });

  it("are read by id, either origin, deleted ones too, in the order asked", async () => {
    await granola();
    const notes = (await setOf("notes"))!;
    const [a, b] = (await page(`setId=${notes.id}`)).documents;
    const mine = (await upload(GENERAL)).body.document;
    await call("DELETE", `${DOCS}/${mine.id}`);
    expect(
      (await byIds([b!.id, "doc_nowhere", mine.id, a!.id, b!.id])).map((d) => [
        d.id,
        d.status,
      ]),
    ).toEqual([
      [b!.id, "uploaded"],
      [mine.id, "deleted"],
      [a!.id, "uploaded"],
    ]);
    expect((await page(`ids=${a!.id}`)).nextPageToken).toBe("");
    const many = Array.from({ length: 101 }, (_, i) => `ids=d${i}`).join("&");
    expect(refusal(await call("GET", `${DOCS}?${many}`))).toEqual([
      INVALID_ARGUMENT,
      "ids may name at most 100 documents",
    ]);
    for (const extra of [`setId=${notes.id}`, "pageToken=50"])
      expect(
        refusal(await call("GET", `${DOCS}?ids=${a!.id}&${extra}`)),
      ).toEqual([
        INVALID_ARGUMENT,
        "ids takes no set_id, page_token or page_size: it lists those documents only",
      ]);
  });

  it("follow the connection's name, and go with the connection", async () => {
    const connectorId = await granola(true);
    await call("PATCH", `${WS}/connectors/${connectorId}`, {
      name: "Sales calls",
    });
    expect((await setOf("notes"))!.connector!.connectorName).toBe(
      "Sales calls",
    );
    const notes = (await setOf("notes"))!;
    const [note] = (await page(`setId=${notes.id}`)).documents;
    expect(refusal(await call("DELETE", `${DOCS}/${note!.id}`))).toEqual([
      FAILED_PRECONDITION,
      "this document belongs to the Sales calls connection; change its settings there",
    ]);

    expect(
      (await call("DELETE", `${WS}/connectors/${connectorId}`)).status,
    ).toBe(200);
    expect((await sets()).map((s) => s.id)).toEqual([GENERAL]);
    expect((await byIds([note!.id]))[0]!.status).toBe("deleted");
    expect(refusal(await call("DELETE", `${DOCS}/${note!.id}`))).toEqual([
      FAILED_PRECONDITION,
      "this document belongs to a connection; change its settings there",
    ]);
  });
});
