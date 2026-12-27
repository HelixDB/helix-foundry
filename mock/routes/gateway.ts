import { createHash } from "node:crypto";
import type { SharePointServerConnectorConfig } from "../../src/shared/wfe";
import { fail, ok, type MockReply } from "../http";
import { config, onReset } from "../state";
import { queueEventSync, storedConnector } from "./data";
import type {
  MockAudiences,
  MockSourceDocument,
  MockStream,
  SyncedSnapshot,
} from "./data-sources";

// SharePoint Server connections (kind sharepoint_server), as the backend
// serves what a customer's Helix Gateway pushes to one
// (plans/SHAREPOINT_SERVER_PUSH.md; server/api/gateway.go, package gateway and
// store/foundry_gateway.go): its documents, tombstones and audience
// snapshot parts, with the backend's rules, messages, client-token replays
// and reasons. No route pushes: /__mock/gateway/{connectorId}/{route}
// (mock/server.ts; `mock.pushGateway` in the e2e) stands in for the
// gateway's request to the foundry-events door, with no token. A write
// that changes what a sync reads queues one, as an API source's send does
// (`eventSyncMs`); the sync writes the live documents as the table
// `documents` and the set "Documents", and the last complete snapshot as
// the connection's audiences. `{"gatewayMaxDocuments": n}` lowers the 1,000
// documents a connection holds, to fill one.

type Knobs = { gatewayMaxDocuments?: number };
const knobs = config as typeof config & Knobs;

const MAX_BATCH = 100,
  MAX_DELETE = 1000,
  MAX_PARTS = 16,
  MAX_PEOPLE = 100_000,
  MAX_ITEMS = 1000,
  MAX_TEXT_BYTES = 1 << 20;

type Doc = {
  seq: number;
  version: string;
  library: string;
  title: string;
  url: string;
  modifiedAt: string;
  item: string;
  sha: string;
  text: string;
  deleted: boolean;
};
type Person = { email: string; guest?: boolean };
type Item = { id: string; everyone?: boolean; members?: string[] };
type Part = {
  generation: number;
  part: number;
  parts: number;
  people: Person[];
  items: Item[];
};
type Snapshot = {
  generation: number;
  people: Person[];
  items: Item[];
  at: string;
};
type Write = { kind: string; request: string; answer: object };
type State = {
  seq: number;
  docs: Map<string, Doc>;
  writes: Map<string, Write>;
  parts: Part[];
  snapshot?: Snapshot;
};

const states = new Map<string, State>();
onReset(() => states.clear());
const stateOf = (connectorId: string): State => {
  let s = states.get(connectorId);
  if (!s) {
    s = { seq: 0, docs: new Map(), writes: new Map(), parts: [] };
    states.set(connectorId, s);
  }
  return s;
};
const sha256 = (s: string) => createHash("sha256").update(s).digest("hex");
const utf8 = new TextEncoder();
const refuse = (message: string) => fail("INVALID_ARGUMENT", message);
const withReason = (reply: MockReply, reason: string): MockReply => ({
  ...reply,
  body: {
    ...(reply.body as object),
    details: [
      {
        "@type": "type.googleapis.com/google.rpc.ErrorInfo",
        reason,
        domain: "foundry.helix-db.com",
      },
    ],
  },
});
const printable = (s: unknown, max: number, space = false): s is string =>
  typeof s === "string" &&
  s.length > 0 &&
  s.length <= max &&
  [...s].every((c) => c >= " " && c <= "~" && (space || c !== " "));
const named = (s: unknown): s is string =>
  typeof s === "string" &&
  s !== "" &&
  [...s].length <= 255 &&
  s.trim() === s &&
  !/\p{Cc}/u.test(s);
const validToken = (t: unknown): t is string =>
  printable(t, 64) && t.length >= 16;
const tokenRefusal = refuse(
  "client_token must be 16 to 64 printable ASCII characters with no spaces: a new random value, such as a UUID, for each request",
);
/** An email as people are matched: trimmed and lowercased; "" for none. */
function email(raw: unknown): string {
  if (typeof raw !== "string") return "";
  const a = raw.trim().toLowerCase(),
    at = a.indexOf("@");
  return at > 0 &&
    at < a.length - 1 &&
    a.indexOf("@", at + 1) < 0 &&
    !/\s/.test(a) &&
    a.length <= 320
    ? a
    : "";
}

/** The live documents a connection holds. */
const live = (s: State) =>
  [...s.docs.values()].filter((d) => !d.deleted).length;

/**
 * Sends one write: the connection's kind first, then a replay of its client
 * token, then the write.
 */
function write(
  connectorId: string,
  kind: string,
  token: string,
  body: unknown,
  apply: (s: State) => { answer: object; changed: boolean } | MockReply,
): MockReply {
  const c = storedConnector(connectorId);
  if (!c) return fail("NOT_FOUND", "connector not found");
  if (c.kind !== "sharepoint_server")
    return withReason(
      fail(
        "FAILED_PRECONDITION",
        `connector ${c.id} is not a SharePoint Server connection`,
      ),
      "FOUNDRY_NOT_GATEWAY_SOURCE",
    );
  if (c.paused)
    return withReason(
      fail(
        "FAILED_PRECONDITION",
        `this SharePoint Server connection is paused: ${c.paused}. Resume it from its page in Foundry, then send again`,
      ),
      "FOUNDRY_GATEWAY_PAUSED",
    );
  const s = stateOf(connectorId),
    request = sha256(JSON.stringify(body)),
    stored = s.writes.get(token);
  if (stored) {
    if (stored.kind !== kind || stored.request !== request)
      return refuse(
        "client_token was already used for a different request; use a new client_token for each request",
      );
    return ok({ ...stored.answer, replayed: true });
  }
  const applied = apply(s);
  if ("status" in applied) return applied;
  s.writes.set(token, { kind, request, answer: applied.answer });
  if (applied.changed) queueEventSync(c);
  return ok({ ...applied.answer, replayed: false });
}

function upsert(connectorId: string, body: unknown): MockReply {
  const b = (body || {}) as { client_token?: unknown; documents?: unknown };
  if (!validToken(b.client_token)) return tokenRefusal;
  const docs = Array.isArray(b.documents)
    ? (b.documents as Record<string, unknown>[])
    : [];
  if (!docs.length || docs.length > MAX_BATCH)
    return refuse(
      `an upsert holds 1 to ${MAX_BATCH} documents; this one holds ${docs.length}`,
    );
  const seen = new Set<string>();
  for (const [i, d] of docs.entries()) {
    const at =
        typeof d.modified_at === "string" ? Date.parse(d.modified_at) : NaN,
      year = new Date(at).getUTCFullYear(),
      text = typeof d.text === "string" ? d.text : "";
    const why = !printable(d.external_id, 255)
      ? "external_id must be 1 to 255 printable ASCII characters with no space"
      : !printable(d.version, 128, true)
        ? "version must be 1 to 128 printable ASCII characters"
        : !named(d.library)
          ? "library must be 1 to 255 characters, with no control character or space around them"
          : !named(d.title)
            ? "title must be 1 to 255 characters, with no control character or space around them"
            : Number.isNaN(at) || year < 1000 || year > 9999
              ? "modified_at must be an RFC 3339 time in the years 1000 to 9999"
              : !printable(d.item, 255)
                ? "item must be 1 to 255 printable ASCII characters with no space: the permission scope the file inherits from"
                : !text
                  ? "text is empty: send the file's Markdown"
                  : utf8.encode(text).length > MAX_TEXT_BYTES
                    ? `text is ${utf8.encode(text).length} bytes; a document holds at most ${MAX_TEXT_BYTES}`
                    : "";
    if (why)
      return refuse(
        `documents[${i}] (${JSON.stringify(d.external_id)}): ${why}`,
      );
    if (seen.has(d.external_id as string))
      return refuse(
        `documents[${i}]: external_id ${JSON.stringify(d.external_id)} is in the batch twice`,
      );
    seen.add(d.external_id as string);
  }
  return write(connectorId, "documents", b.client_token, body, (s) => {
    let holds = live(s),
      unchanged = 0;
    const changed = docs.filter((d) => {
      const held = s.docs.get(d.external_id as string);
      if (
        held &&
        !held.deleted &&
        held.version === d.version &&
        held.sha === sha256(d.text as string)
      ) {
        unchanged += 1;
        return false;
      }
      if (!held || held.deleted) holds += 1;
      return true;
    });
    const max = knobs.gatewayMaxDocuments ?? 1000;
    if (holds > max)
      return withReason(
        fail(
          "FAILED_PRECONDITION",
          `this upsert would leave the connection holding ${holds} documents, and a SharePoint Server connection keeps at most ${max}: delete documents, or narrow the libraries the gateway sends`,
        ),
        "FOUNDRY_GATEWAY_FULL",
      );
    for (const d of changed) {
      const url = typeof d.url === "string" ? d.url : "";
      s.seq += 1;
      s.docs.set(d.external_id as string, {
        seq: s.seq,
        version: d.version as string,
        library: d.library as string,
        title: d.title as string,
        url: /^https:\/\/[^/]/.test(url) && url.length <= 2048 ? url : "",
        modifiedAt: new Date(Date.parse(d.modified_at as string)).toISOString(),
        item: d.item as string,
        sha: sha256(d.text as string),
        text: d.text as string,
        deleted: false,
      });
    }
    return {
      answer: {
        seq: s.seq,
        stored: changed.length,
        unchanged,
        documents: holds,
      },
      changed: changed.length > 0,
    };
  });
}

function remove(connectorId: string, body: unknown): MockReply {
  const b = (body || {}) as { client_token?: unknown; external_ids?: unknown };
  if (!validToken(b.client_token)) return tokenRefusal;
  const ids = Array.isArray(b.external_ids)
    ? (b.external_ids as unknown[])
    : [];
  if (!ids.length || ids.length > MAX_DELETE)
    return refuse(
      `a delete names 1 to ${MAX_DELETE} external ids; this one names ${ids.length}`,
    );
  for (const [i, x] of ids.entries()) {
    if (!printable(x, 255))
      return refuse(
        `external_ids[${i}] must be 1 to 255 printable ASCII characters with no space`,
      );
    if (ids.indexOf(x) !== i)
      return refuse(`external_ids[${i}]: ${JSON.stringify(x)} is named twice`);
  }
  return write(connectorId, "delete", b.client_token, body, (s) => {
    let deleted = 0;
    for (const x of ids as string[]) {
      const d = s.docs.get(x);
      if (!d || d.deleted) continue;
      s.seq += 1;
      Object.assign(d, { seq: s.seq, deleted: true, text: "" });
      deleted += 1;
    }
    return {
      answer: {
        seq: s.seq,
        deleted,
        absent: ids.length - deleted,
        documents: live(s),
      },
      changed: deleted > 0,
    };
  });
}

function audiencePart(connectorId: string, body: unknown): MockReply {
  const b = (body || {}) as Record<string, unknown>;
  if (!validToken(b.client_token)) return tokenRefusal;
  const generation = Number(b.generation),
    n = Number(b.part),
    parts = Number(b.parts);
  if (!Number.isInteger(generation) || generation < 1)
    return refuse(
      "generation must be a positive number the gateway raises for each snapshot",
    );
  if (
    !Number.isInteger(parts) ||
    parts < 1 ||
    parts > MAX_PARTS ||
    !Number.isInteger(n) ||
    n < 1 ||
    n > parts
  )
    return refuse(`part must be 1 to parts, and parts 1 to ${MAX_PARTS}`);
  const people = (Array.isArray(b.people) ? b.people : []) as Person[],
    items = (Array.isArray(b.items) ? b.items : []) as Item[];
  if (people.length > MAX_PEOPLE)
    return refuse(`a snapshot lists at most ${MAX_PEOPLE} people`);
  if (items.length > MAX_ITEMS)
    return refuse(`a snapshot lists at most ${MAX_ITEMS} items`);
  const part: Part = { generation, part: n, parts, people: [], items: [] };
  for (const [i, p] of people.entries()) {
    const e = email(p?.email);
    if (!e)
      return refuse(
        `people[${i}]: ${JSON.stringify(p?.email)} is not an email address`,
      );
    part.people.push({ email: e, guest: !!p.guest });
  }
  for (const [i, item] of items.entries()) {
    if (!printable(item?.id, 255))
      return refuse(
        `items[${i}]: id must be 1 to 255 printable ASCII characters with no space`,
      );
    if (item.everyone && item.members?.length)
      return refuse(
        `items[${i}] (${JSON.stringify(item.id)}): an item is shared with everyone or lists its members, not both`,
      );
    const members: string[] = [];
    for (const [j, m] of (item.members || []).entries()) {
      const e = email(m);
      if (!e)
        return refuse(
          `items[${i}].members[${j}]: ${JSON.stringify(m)} is not an email address`,
        );
      members.push(e);
    }
    part.items.push({ id: item.id, everyone: !!item.everyone, members });
  }
  return write(connectorId, "audiences", b.client_token, body, (s) => {
    const held = s.snapshot?.generation;
    if (held !== undefined && generation <= held)
      return withReason(
        fail(
          "FAILED_PRECONDITION",
          `snapshot ${generation} is not newer than snapshot ${held}, the last complete one: send each snapshot with a higher generation`,
        ),
        "FOUNDRY_GATEWAY_STALE_SNAPSHOT",
      );
    s.parts = s.parts.filter((p) => p.generation >= generation);
    if (s.parts.some((p) => p.generation === generation && p.parts !== parts))
      return refuse(
        `snapshot ${generation} was sent in another number of parts than ${parts}`,
      );
    s.parts = [
      ...s.parts.filter((p) => !(p.generation === generation && p.part === n)),
      part,
    ];
    const mine = s.parts.filter((p) => p.generation === generation);
    const answer = {
      generation,
      received: mine.length,
      parts,
      complete: false,
    };
    if (mine.length < parts) return { answer, changed: false };
    s.parts = s.parts.filter((p) => p.generation !== generation);
    const assembled = assemble(mine);
    if (typeof assembled === "string") return refuse(assembled);
    s.snapshot = assembled;
    return { answer: { ...answer, complete: true }, changed: true };
  });
}

// gateway.Assemble: each person once (a guest in any part a guest), each
// item in one part only, every member one of the people.
function assemble(parts: Part[]): Snapshot | string {
  const generation = parts[0]!.generation,
    people = new Map<string, Person>(),
    items = new Map<string, Item>();
  for (const p of parts) {
    for (const person of p.people)
      people.set(person.email, {
        email: person.email,
        guest: !!(people.get(person.email)?.guest || person.guest),
      });
    for (const item of p.items) {
      if (items.has(item.id))
        return `snapshot ${generation} lists item ${JSON.stringify(item.id)} twice`;
      items.set(item.id, {
        ...item,
        members: [...new Set(item.members)].sort(),
      });
    }
  }
  for (const item of items.values())
    for (const m of item.members || [])
      if (!people.has(m))
        return `snapshot ${generation}: item ${JSON.stringify(item.id)} lists ${m}, who is not among its people`;
  return {
    generation,
    people: [...people.values()],
    items: [...items.values()],
    at: new Date().toISOString(),
  };
}

function handshake(connectorId: string): MockReply {
  const c = storedConnector(connectorId);
  if (!c) return fail("NOT_FOUND", "connector not found");
  const s = stateOf(connectorId);
  return ok({
    seq: s.seq,
    documents: [...s.docs.entries()]
      .filter(([, d]) => !d.deleted)
      .map(([id, d]) => ({ external_id: id, version: d.version }))
      .sort((a, b) => (a.external_id < b.external_id ? -1 : 1)),
    audiences: s.snapshot
      ? { generation: s.snapshot.generation, received_at: s.snapshot.at }
      : null,
    limits: {
      max_documents: knobs.gatewayMaxDocuments ?? 1000,
      max_batch_documents: MAX_BATCH,
      max_text_bytes: MAX_TEXT_BYTES,
      max_body_bytes: 2 << 20,
      max_delete_ids: MAX_DELETE,
      max_audience_parts: MAX_PARTS,
      max_people: MAX_PEOPLE,
      max_items: MAX_ITEMS,
    },
  });
}

/**
 * A gateway's request to the door, by route: `gateway` (the handshake),
 * `documents`, `documents:delete` or `audiences`. Bodies and answers are
 * the protocol's JSON, snake_case, as the door takes and gives them.
 */
export function pushGateway(
  connectorId: string,
  route: string,
  body: unknown,
): MockReply {
  switch (route) {
    case "gateway":
      return handshake(connectorId);
    case "documents":
      return upsert(connectorId, body);
    case "documents:delete":
      return remove(connectorId, body);
    case "audiences":
      return audiencePart(connectorId, body);
  }
  return fail("NOT_FOUND", "no such route");
}

// ---------------------------------------------------------------- For ./data.ts

/** A sync's one table: the connection's live documents. */
export function syncGateway(connectorId: string): SyncedSnapshot[] {
  return [
    {
      name: "documents",
      columns: [
        "external_id",
        "version",
        "library",
        "title",
        "url",
        "modified_at",
        "item",
      ].map((name) => ({ name, type: "string", nullable: name === "url" })),
      primaryKey: ["external_id"],
      rows: live(stateOf(connectorId)),
    },
  ];
}

/** Its one stream, "Documents": every live document's Markdown. */
export function gatewayStreams(
  connectorId: string,
  settings: SharePointServerConnectorConfig,
): { stream: MockStream; documents: MockSourceDocument[] }[] {
  return [
    {
      stream: {
        name: "documents",
        table: "documents",
        title: "Documents",
        description:
          settings.description ||
          "Files of on-premises SharePoint document libraries, converted to Markdown by the customer's Helix Gateway.",
        mediaType: "text/markdown",
      },
      documents: [...stateOf(connectorId).docs.entries()]
        .filter(([, d]) => !d.deleted)
        .map(([externalId, d]) => ({
          externalId,
          version: d.version,
          at: d.modifiedAt,
          title: d.title,
          url: d.url,
          text: d.text,
        })),
    },
  ];
}

/**
 * Its audiences, from the last complete snapshot, or why not: none yet, or
 * one over a day old.
 */
export function gatewayAudiences(connectorId: string): MockAudiences | string {
  const snap = stateOf(connectorId).snapshot;
  if (!snap)
    return "the Helix Gateway has not sent who can see what yet: check that its sync to Helix Foundry is on";
  if (Date.now() - Date.parse(snap.at) > 24 * 3600_000)
    return `the Helix Gateway last sent who can see what on ${snap.at}: check that it is running`;
  return {
    people: snap.people.map((p) => ({ email: p.email, guest: !!p.guest })),
    items: snap.items.map((i) => ({
      key: i.id,
      members: i.everyone ? "everyone" : i.members || [],
    })),
  };
}

/** Drops what a deleted connection's gateway pushed. */
export const forgetGateway = (connectorId: string) =>
  void states.delete(connectorId);

/**
 * The permission scope a connection's document was pushed with, by its
 * external id (access.DocumentRef.Item); "" for none.
 */
export const gatewayItem = (connectorId: string, externalId: string) =>
  states.get(connectorId)?.docs.get(externalId)?.item || "";
