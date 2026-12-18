import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { Connector, FoundryDocumentSet } from "@/shared/wfe";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { db, resetState } from "../../mock/state";

// Tables a connection leaves out (ConnectorConfig.excludedTables), as the
// WFE's exclusionAllowed and excludedTables check them and the syncer
// honours them: never read or stored, what they held and the documents
// written from them dropped at the next sync.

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
const WS = "/v1/workspaces/ws_acme/foundry";
const granola = (excludedTables?: { tables: string[] }) => ({
  granola: { apiKey: "grn_team1234", transcripts: false },
  ...(excludedTables ? { excludedTables } : {}),
});
const refused = async (r: Promise<MockReply & { body: any }>) => {
  const reply = await r;
  return [reply.status, reply.body.message];
};
const read = async (id: string): Promise<Connector> =>
  (await call("GET", `${WS}/connectors/${id}`)).body.connector;
const notes = async (connectorId: string) =>
  (
    (await call("GET", `${WS}/document-sets`)).body.sets as FoundryDocumentSet[]
  ).find(
    (s) =>
      s.connector?.connectorId === connectorId &&
      s.connector.stream === "notes",
  )?.documents;
/** Runs a sync to its end: syncs take about 2.5 s. */
async function sync(id: string) {
  const queued = await call("POST", `${WS}/connectors/${id}:sync`, {});
  expect(queued.status, JSON.stringify(queued.body)).toBe(200);
  vi.setSystemTime(Date.now() + 3000);
}
const synced = async (id: string) =>
  (await read(id)).tables!.map((t) => t.name);

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-12-18T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("tables a connection leaves out", () => {
  it("marks them at a test without checking names, and keeps them sorted once saved", async () => {
    const tested = await call("POST", `${WS}/connectors:test`, {
      config: granola({ tables: ["spaces", "folders", "spaces", "nope"] }),
    });
    expect(tested.status).toBe(200);
    expect(
      tested.body.discovery.tables
        .filter((t: { excluded?: boolean }) => t.excluded)
        .map((t: { name: string }) => t.name),
    ).toEqual(["folders", "spaces"]);
    expect(tested.body.config.excludedTables).toEqual({
      tables: ["folders", "nope", "spaces"],
    });

    const created = await call("POST", `${WS}/connectors`, {
      name: "Granola",
      config: granola({ tables: ["spaces", "folders", "spaces"] }),
    });
    expect(created.status).toBe(200);
    const c: Connector = created.body.connector;
    expect(c.config).toEqual({
      ...granola({ tables: ["folders", "spaces"] }),
      granola: { apiKey: "", transcripts: false },
    });
    expect(
      created.body.discovery.tables
        .filter((t: { excluded?: boolean }) => t.excluded)
        .map((t: { name: string }) => t.name),
    ).toEqual(["folders", "spaces"]);
    await sync(c.id);
    expect(await synced(c.id)).toEqual([
      "note_attendees",
      "note_folders",
      "notes",
    ]);
  });

  it("refuses a name its test doesn't list, every table, and kinds that choose or have no tables", async () => {
    const create = (config: unknown) =>
      call("POST", `${WS}/connectors`, { name: "x", config });
    expect(await refused(create(granola({ tables: ["people"] })))).toEqual([
      400,
      'Granola has no table "people" to leave out: test the connection to see its tables',
    ]);
    // Names are as the source writes them: case counts.
    expect((await create(granola({ tables: ["Notes"] }))).status).toBe(400);
    expect(
      await refused(
        create(
          granola({
            tables: [
              "folders",
              "note_attendees",
              "note_folders",
              "notes",
              "spaces",
            ],
          }),
        ),
      ),
    ).toEqual([400, "leave at least one table to sync"]);
    expect(
      await refused(
        create({
          postgres: {
            host: "db.example.com",
            database: "app",
            user: "ro",
            password: "pw",
          },
          excludedTables: { tables: ["orders"] },
        }),
      ),
    ).toEqual([
      400,
      "PostgreSQL chooses the tables it syncs: choose fewer instead of leaving some out",
    ]);
    expect(
      await refused(
        call("POST", `${WS}/connectors:test`, {
          config: {
            events: { description: "x" },
            excludedTables: { tables: ["events"] },
          },
        }),
      ),
    ).toEqual([400, "API source connections have no tables to leave out"]);
    expect(
      await refused(
        create({
          slack: { helixApp: { noticeVersion: 1 } },
          excludedTables: { tables: ["messages"] },
        }),
      ),
    ).toEqual([
      400,
      "a Slack connection through Helix's Slack app reads every table; to leave tables out, connect with your own app's token",
    ]);
    // Leaving nothing out is no exclusion at all.
    expect((await create(granola({ tables: [] }))).status).toBe(200);
  });

  it("drops what a table held and its documents at the next sync, and reads it again once ticked", async () => {
    const created = await call("POST", `${WS}/connectors`, {
      name: "Granola",
      config: granola(),
    });
    const id: string = created.body.connector.id;
    await sync(id);
    expect(await synced(id)).toContain("notes");
    expect(await notes(id)).toBe(418);

    const patch = (excludedTables?: { tables: string[] }) =>
      call("PATCH", `${WS}/connectors/${id}`, {
        config: granola(excludedTables),
      });
    expect(await refused(patch({ tables: ["notes", "people"] }))).toEqual([
      400,
      'Granola has no table "people" to leave out: test the connection to see its tables',
    ]);
    const saved = await patch({ tables: ["notes", "spaces"] });
    expect(saved.status).toBe(200);
    expect(saved.body.connector.config.excludedTables).toEqual({
      tables: ["notes", "spaces"],
    });
    // A changed exclusion queues a sync, which drops them.
    expect(saved.body.connector.lastSync.status).toBe(
      "CONNECTOR_SYNC_STATUS_QUEUED",
    );
    // A second change waits for it, as settings do.
    expect(await refused(patch({ tables: ["notes"] }))).toEqual([
      400,
      "a sync of this connector is queued or running; change its settings once the sync ends",
    ]);
    vi.setSystemTime(Date.now() + 3000);
    expect(await synced(id)).toEqual([
      "folders",
      "note_attendees",
      "note_folders",
    ]);
    expect(await notes(id)).toBe(0);

    // Leaving the field out keeps them, and queues nothing.
    const kept = await call("PATCH", `${WS}/connectors/${id}`, {
      name: "Team Granola",
      config: granola(),
    });
    expect(kept.body.connector.config.excludedTables).toEqual({
      tables: ["notes", "spaces"],
    });
    expect(kept.body.connector.lastSync.status).toBe(
      "CONNECTOR_SYNC_STATUS_SUCCEEDED",
    );

    // Ticked again (an empty list), the next sync reads them.
    const cleared = await patch({ tables: [] });
    expect(cleared.body.connector.config.excludedTables).toBeUndefined();
    vi.setSystemTime(Date.now() + 3000);
    expect(await synced(id)).toEqual([
      "folders",
      "note_attendees",
      "note_folders",
      "notes",
      "spaces",
    ]);
    expect(await notes(id)).toBe(418);
  });
});
