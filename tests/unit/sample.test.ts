import { execFileSync } from "node:child_process";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  Connector,
  FoundryDocumentSet,
  FoundryLoad,
  FoundryQuestion,
} from "@/shared/wfe";
import { fileProblem } from "@/web/areas/documents/model";
import {
  MAX_GOAL,
  MAX_TABLES,
  generationSources,
  newOntologyWizard,
} from "@/web/areas/ontology/model";
import {
  SAMPLE,
  SAMPLE_LOAD_MINUTES,
  heldQuestionKey,
  isSampleSet,
  parseHeldQuestion,
  sampleAnswerTiming,
  sampleInView,
  sampleLoadTiming,
  sampleLoadWait,
  secondsBetween,
  tourFirstAsk,
} from "@/web/areas/ontology/sample";
import { askSuggestions } from "@/web/areas/ontology/ask-model";
import acme from "../../backend/sample/acme.json";
import { readPdfText } from "../../mock/pdf-text";

// The sample company onboarding links to is what
// scripts/sample-company.mjs wrote: every document it lists is served and
// uploadable, its tables are acme.sql's, and its tables and documents name
// each other's rows, so a draft from them has links to find.

const ROOT = join(__dirname, "..", "..");
const DIR = join(ROOT, "public", "samples", "acme");
const bytes = (name: string) => readFileSync(join(DIR, name));
const SQL = readFileSync(join(ROOT, "local", "acme", "acme.sql"), "utf8");

type Row = Record<string, string | number | null>;

/** A table's rows as a script inserts them: text, a number or NULL each. */
function tableIn(sql: string, name: string): Row[] {
  const insert = new RegExp(
    `INSERT INTO ${name} \\(([^)]+)\\) VALUES\\n  \\(([\\s\\S]*?)\\);\\n`,
  ).exec(sql);
  if (!insert) throw new Error(`acme.sql inserts no ${name}`);
  const cols = insert[1]!.split(", ");
  return insert[2]!.split("),\n  (").map((line) => {
    const values = [
      ...line.matchAll(/'((?:[^']|'')*)'|(NULL)|(-?\d+(?:\.\d+)?)/g),
    ].map(([, text, , number]) =>
      text !== undefined
        ? text.replaceAll("''", "'")
        : number !== undefined
          ? Number(number)
          : null,
    );
    expect(values, `${name}: ${line}`).toHaveLength(cols.length);
    return Object.fromEntries(cols.map((c, i) => [c, values[i] ?? null]));
  });
}
const table = (name: string) => tableIn(SQL, name);

describe("sampleInView", () => {
  it("is everywhere while the sample is the only ontology", () => {
    for (const path of ["/", "/data", "/settings/billing"])
      expect(sampleInView(path, "o1", 1)).toBe(true);
  });

  it("is never on the page making a new ontology", () => {
    for (const ontologies of [1, 2])
      expect(sampleInView("/ontology/new", "o1", ontologies)).toBe(false);
  });

  it("is on the sample's own pages and its tour beside other ontologies", () => {
    for (const path of [
      "/ontology/sample",
      "/ontology/o1",
      "/ontology/o1/loads/l1",
      "/explore/o1",
      "/explore/o1/records",
      "/ask/o1",
    ])
      expect(sampleInView(path, "o1", 2)).toBe(true);
  });

  it("is nowhere else beside other ontologies", () => {
    for (const path of [
      "/",
      "/data",
      "/ontology",
      "/ontology/new",
      "/ontology/o2",
      "/ontology/o12",
      "/explore",
      "/explore/o2/records",
      "/ask",
      "/ask/o2",
      "/data/documents/o1",
    ])
      expect(sampleInView(path, "o1", 2)).toBe(false);
  });

  it("reads an id as the app's links write it", () => {
    expect(sampleInView("/ask/o%201", "o 1", 2)).toBe(true);
  });
});

describe("the sample company", () => {
  it("lists exactly the documents served, each one the WFE takes", () => {
    expect(readdirSync(DIR).sort()).toEqual([...SAMPLE.documents].sort());
    expect(SAMPLE.base).toBe("/samples/acme/");
    for (const name of SAMPLE.documents)
      expect(fileProblem({ name, size: statSync(join(DIR, name)).size })).toBe(
        undefined,
      );
  });

  it("is the tables acme-db serves and the backend's ready-made draft maps", () => {
    const draft = readFileSync(
      join(ROOT, "backend", "sample", "acme.json"),
      "utf8",
    );
    const named = new Set(
      [...draft.matchAll(/\{\{table:([^{}]+)\}\}/g)].map((m) => m[1]),
    );
    expect([...named].sort()).toEqual([...SAMPLE.database.tables].sort());
    // acme.sql creates and fills each of them, and no other table.
    const created = [...SQL.matchAll(/CREATE TABLE (\w+) \(/g)].map(
      (m) => m[1],
    );
    expect(created.sort()).toEqual([...SAMPLE.database.tables].sort());
    expect(SAMPLE.database.tables.map((t) => table(t).length)).toEqual([
      40, 121, 45, 363, 327, 225,
    ]);
    expect(SAMPLE.id).toBe("acme");
  });

  // The tour asks the first by itself, and offers the rest: each is answered
  // whole by a count, a group or a few rows, never a list of every account's
  // records, which one answer can't hold.
  it("suggests questions one answer holds whole", () => {
    expect(askSuggestions({ id: "v1", definition: acme })).toEqual([
      "Which roles do our contacts play, and how many hold each?",
      "How much do active subscriptions on each plan bring in each month?",
      "Which invoices are overdue, which accounts owe them, and how much?",
      "Which support tickets aren't solved yet, for which accounts, and who raised them?",
    ]);
  });

  it("fits one generation, and its set and goal fit the WFE's limits", () => {
    expect(SAMPLE.database.tables).toHaveLength(6);
    expect(SAMPLE.database.tables.length).toBeLessThanOrEqual(MAX_TABLES);
    expect([...SAMPLE.set.name].length).toBeLessThanOrEqual(120);
    expect([...SAMPLE.set.description].length).toBeLessThanOrEqual(1000);
    expect([...SAMPLE.goal].length).toBeLessThanOrEqual(MAX_GOAL);
  });

  it("reads every PDF's text", async () => {
    for (const name of SAMPLE.documents.filter((f) => f.endsWith(".pdf"))) {
      const read = await readPdfText(bytes(name));
      expect(read.ok, name).toBe(true);
      expect(read.ok && read.text, name).toContain("Acme Corporation");
    }
  });

  it("has tables whose ids are unique and whose references resolve", () => {
    const [accounts, contacts, subscriptions, invoices, tickets, usage] = [
      "accounts",
      "contacts",
      "subscriptions",
      "invoices",
      "support_tickets",
      "product_usage",
    ].map(table);
    const ids = (rows: Row[], key: string) => {
      const all = rows.map((r) => String(r[key]));
      expect(new Set(all).size, key).toBe(all.length);
      return new Set(all);
    };
    const accountIds = ids(accounts!, "account_id"),
      contactIds = ids(contacts!, "contact_id"),
      subscriptionIds = ids(subscriptions!, "subscription_id");
    ids(invoices!, "invoice_id");
    ids(tickets!, "ticket_id");
    expect(accountIds.size).toBe(40);

    const contactAccount = new Map(
      contacts!.map((c) => [c.contact_id, c.account_id]),
    );
    const subscriptionAccount = new Map(
      subscriptions!.map((s) => [s.subscription_id, s.account_id]),
    );
    for (const c of contacts!) expect(accountIds).toContain(c.account_id);
    for (const s of subscriptions!) expect(accountIds).toContain(s.account_id);
    for (const u of usage!) expect(accountIds).toContain(u.account_id);
    for (const v of invoices!) {
      expect(subscriptionIds).toContain(v.subscription_id);
      expect(subscriptionAccount.get(v.subscription_id)).toBe(v.account_id);
    }
    for (const t of tickets!) {
      expect(contactIds).toContain(t.requester_id);
      expect(contactAccount.get(t.requester_id)).toBe(t.account_id);
    }
    // Every account has its people and one subscription in force, unless
    // it left.
    for (const id of accountIds) {
      expect(
        contacts!.some((c) => c.account_id === id),
        id,
      ).toBe(true);
      const own = subscriptions!.filter((s) => s.account_id === id);
      expect(own.filter((s) => s.status !== "canceled").length, id).toBe(
        own.some(
          (s) => s.cancel_reason && s.cancel_reason !== "Upgraded to Growth",
        )
          ? 0
          : 1,
      );
    }
  });

  it("names in its documents only tickets, invoices and people its tables hold", async () => {
    const [contacts, invoices, tickets] = [
      "contacts",
      "invoices",
      "support_tickets",
    ].map(table);
    const text = (
      await Promise.all(
        SAMPLE.documents.map(async (name) => {
          if (name.endsWith(".md")) return bytes(name).toString("utf8");
          const read = await readPdfText(bytes(name));
          return read.ok ? read.text : "";
        }),
      )
    ).join("\n");
    const ticketIds = new Set(tickets!.map((t) => t.ticket_id)),
      invoiceIds = new Set(invoices!.map((v) => v.invoice_id));
    const named = (pattern: RegExp) =>
      [...text.matchAll(pattern)].map((m) => m[0]);
    expect(named(/\bT-\d{4}\b/g).length).toBeGreaterThan(10);
    for (const id of named(/\bT-\d{4}\b/g)) expect(ticketIds).toContain(id);
    expect(named(/\bINV-\d{5}\b/g)).not.toHaveLength(0);
    for (const id of named(/\bINV-\d{5}\b/g)) expect(invoiceIds).toContain(id);
    for (const person of [
      "Dana Okafor",
      "Miguel Serrano",
      "Ingrid Halvorsen",
      "Tom Becker",
      "Priya Natarajan",
      "Gareth Lloyd",
      "Marcus Bell",
    ]) {
      expect(text).toContain(person);
      expect(contacts!.map((c) => c.full_name)).toContain(person);
    }
  });
});

// Where the sample's database runs: a local stack's acme-db with no TLS,
// or a stamp's RDS, trusted through public/samples/rds-ca.pem.
describe("the sample company's database", () => {
  afterEach(() => {
    vi.unstubAllEnvs();
    vi.unstubAllGlobals();
    vi.resetModules();
  });
  const load = async (env: Record<string, string>) => {
    for (const [k, v] of Object.entries(env)) vi.stubEnv(k, v);
    vi.resetModules();
    return import("@/web/areas/ontology/sample");
  };

  it("is the stack's acme-db in a local build, with no TLS", async () => {
    const sample = await load({
      NEXT_PUBLIC_FOUNDRY_MODE: "local",
      NEXT_PUBLIC_SAMPLE_DB_HOST: "acme-db",
    });
    expect(await sample.sampleDatabaseConfig()).toEqual({
      postgres: {
        host: "acme-db",
        port: 5432,
        database: "acme",
        user: "acme_reader",
        password: "acme",
        disableTls: true,
      },
    });
  });

  it("is the stamp's RDS when hosted, trusting Amazon's RDS roots", async () => {
    const host = "helix-dev-sample.example.us-east-2.rds.amazonaws.com";
    const sample = await load({ NEXT_PUBLIC_SAMPLE_DB_HOST: host });
    const pem = readFileSync(join(DIR, "..", "rds-ca.pem"), "utf8");
    const fetch = vi.fn(async (url: string) =>
      url === "/samples/rds-ca.pem"
        ? new Response(pem)
        : new Response("", { status: 404 }),
    );
    vi.stubGlobal("fetch", fetch);
    const config = await sample.sampleDatabaseConfig();
    if (!("postgres" in config)) throw new Error("not a PostgreSQL config");
    expect(config.postgres).toMatchObject({ host, ca: pem });
    expect(config.postgres).not.toHaveProperty("disableTls");
    // us-east-1's and us-east-2's roots: RSA2048, RSA4096 and ECC384 each.
    expect(pem.match(/BEGIN CERTIFICATE/g)).toHaveLength(6);
  });

  it("says so when the certificate can't be read", async () => {
    const sample = await load({ NEXT_PUBLIC_SAMPLE_DB_HOST: "db.example" });
    vi.stubGlobal("fetch", async () => new Response("", { status: 503 }));
    await expect(sample.sampleDatabaseConfig()).rejects.toThrow(
      "couldn’t read the sample database’s certificate",
    );
  });

  it("is set per build: local, dev and prod", async () => {
    const host = async (env: Record<string, string>) => {
      vi.unstubAllEnvs();
      for (const [k, v] of Object.entries(env)) vi.stubEnv(k, v);
      vi.resetModules();
      const config = (await import("../../next.config")).default;
      return config.env?.NEXT_PUBLIC_SAMPLE_DB_HOST;
    };
    expect(await host({ NEXT_PUBLIC_FOUNDRY_MODE: "local" })).toBe("acme-db");
    expect(await host({ NEXT_PUBLIC_APP_ENV: "prod" })).toMatch(
      /^helix-prod-sample\.[a-z0-9]+\.us-east-1\.rds\.amazonaws\.com$/,
    );
    expect(await host({ NEXT_PUBLIC_APP_ENV: "dev" })).toMatch(
      /^helix-dev-sample\.[a-z0-9]+\.us-east-2\.rds\.amazonaws\.com$/,
    );
  });
});

// Only the sample's own ontology draws on the sample's data. Each @example is
// checked here.
describe("the sample's sources", () => {
  afterEach(() => {
    vi.unstubAllEnvs();
    vi.resetModules();
  });
  // SAMPLE reads its host once, as a build fixes it.
  const load = async (host: string) => {
    vi.stubEnv("NEXT_PUBLIC_SAMPLE_DB_HOST", host);
    vi.resetModules();
    return import("@/web/areas/ontology/sample");
  };
  const postgres = {
    host: "db.example",
    port: 5432,
    database: "acme",
    user: "acme_reader",
  };
  const connector = (
    name: string,
    config: Connector["config"],
    kind = "postgres",
  ): Connector => ({
    id: name,
    kind,
    name,
    config,
    tables: [{ name: "accounts" }],
  });
  const sampleDb = connector("Acme Corp", { postgres });

  it("knows the connector by what it connects to, whatever it is called", async () => {
    const { isSampleConnector } = await load("db.example");
    expect(isSampleConnector(sampleDb)).toBe(true);
    expect(isSampleConnector(connector("Renamed", { postgres }))).toBe(true);
  });

  it("leaves a look-alike as the user's own", async () => {
    const { isSampleConnector } = await load("db.example");
    for (const own of [
      connector("Acme Corp", {
        postgres: { ...postgres, host: "mine.example" },
      }),
      connector("Acme Corp", { postgres: { ...postgres, database: "mine" } }),
      connector("Acme Corp", { postgres: { ...postgres, user: "me" } }),
      // The same address on another engine, and a kind with no database.
      connector("Acme Corp", { mysql: postgres }, "mysql"),
      connector("Acme Corp", { stripe: { apiKey: "" } }, "stripe"),
      connector("Acme Corp", null),
      connector("Acme Corp", undefined),
    ])
      expect(isSampleConnector(own), JSON.stringify(own)).toBe(false);
  });

  it("finds no connector in a build with no sample database", async () => {
    const { isSampleConnector } = await load("");
    expect(isSampleConnector(sampleDb)).toBe(false);
    expect(
      isSampleConnector(
        connector("Acme Corp", { postgres: { ...postgres, host: "" } }),
      ),
    ).toBe(false);
  });

  it("knows the set as the sample's page finds it", () => {
    expect(isSampleSet({ id: "s1", name: SAMPLE.set.name })).toBe(true);
    expect(isSampleSet({ id: "s2", name: "General" })).toBe(false);
    expect(isSampleSet({ id: "s3" })).toBe(false);
    // A connection's own set is the connection's, whatever it is called.
    expect(
      isSampleSet({
        id: "s4",
        name: SAMPLE.set.name,
        connector: { connectorId: "c1" },
      }),
    ).toBe(false);
  });

  describe("taken out of what a draft is checked and sent from", () => {
    const set: FoundryDocumentSet = { id: "sample", name: SAMPLE.set.name },
      general: FoundryDocumentSet = { id: "general", name: "General" },
      document = (id: string, setId: string) => ({
        id,
        setId,
        mediaType: "text/markdown",
        status: "uploaded" as const,
      }),
      documents = [document("d1", "sample"), document("d2", "general")];
    const mine = {
      ...connector("Acme Corp", {
        postgres: { ...postgres, host: "mine.example" },
      }),
      id: "mine",
    };
    // What the wizard, Generate and the setup do with what the workspace holds.
    const own = async (connectors: Connector[], sets: FoundryDocumentSet[]) => {
      const { isSampleConnector } = await load("db.example");
      return {
        connectors: connectors.filter((c) => !isSampleConnector(c)),
        sets: sets.filter((s) => !isSampleSet(s)),
        documents,
      };
    };

    it("sends no connector, never an empty list, for every synced one with only the sample's", async () => {
      const { state, request } = generationSources(
        { connectorIds: null, eventSources: new Map(), setIds: new Set() },
        await own([sampleDb], [set]),
      );
      expect(request).toEqual({ noConnectors: true, documentSetIds: [] });
      expect(state).toEqual({
        kind: "blocked",
        reason: "Connect your data or upload documents to continue.",
      });
    });

    it("keeps a look-alike among every synced one", async () => {
      const { request } = generationSources(
        { connectorIds: null, eventSources: new Map(), setIds: new Set() },
        await own([sampleDb, mine], [set]),
      );
      expect(request).toEqual({ connectorIds: [mine.id], documentSetIds: [] });
    });

    it("counts a choice made earlier that names them as gone, with the set's documents", async () => {
      const { state, request } = generationSources(
        {
          connectorIds: new Set([sampleDb.id]),
          eventSources: new Map(),
          setIds: new Set([set.id]),
        },
        await own([sampleDb], [set]),
      );
      expect(request).toEqual({ noConnectors: true, documentSetIds: [] });
      expect(state.kind).toBe("blocked");
    });

    it("leaves the sets chosen beside them", async () => {
      const { state, request } = generationSources(
        {
          connectorIds: null,
          eventSources: new Map(),
          setIds: new Set([set.id, general.id]),
        },
        await own([sampleDb], [set, general]),
      );
      expect(request).toEqual({
        noConnectors: true,
        documentSetIds: [general.id],
      });
      expect(state).toEqual({
        kind: "ready",
        summary: "General: 1 document",
      });
    });

    it("names a new ontology from what is left", async () => {
      const wizard = newOntologyWizard(
        {
          company: null,
          draftedName: "",
          name: "",
          database: null,
          connectorIds: null,
          eventSources: new Map(),
          setIds: new Set([set.id, general.id]),
          goal: "",
        },
        { projects: [], ...(await own([sampleDb], [set, general])) },
        "Mine",
        "review",
      );
      expect(wizard.request?.name).toBe("General");
      expect(wizard.request?.generate).toEqual({
        noConnectors: true,
        documentSetIds: [general.id],
      });
    });

    it("stays for the sample's own ontology, which reads them all", () => {
      const { request } = generationSources(
        {
          connectorIds: null,
          eventSources: new Map(),
          setIds: new Set([set.id]),
        },
        { connectors: [sampleDb], sets: [set, general], documents },
      );
      expect(request).toEqual({
        connectorIds: [sampleDb.id],
        documentSetIds: [set.id],
      });
    });
  });
});

// The tour says how long each step took, from Helix's own times, so a slow
// step shows in its events (src/web/analytics.ts SampleTiming).
describe("the sample tour's timings", () => {
  it("counts whole seconds between two of Helix's times", () => {
    expect(
      secondsBetween("2026-11-12T10:00:00Z", "2026-11-12T10:01:30.6Z"),
    ).toBe(91);
    expect(secondsBetween("2026-11-12T10:00:00Z", "2026-11-12T10:00:00Z")).toBe(
      0,
    );
  });

  it("says nothing of a time Helix didn't give, or a span that runs backwards", () => {
    expect(secondsBetween("2026-11-12T10:00:00Z", null)).toBeUndefined();
    expect(secondsBetween(undefined, "2026-11-12T10:00:00Z")).toBeUndefined();
    expect(secondsBetween("2026-11-12T10:00:00Z", "soon")).toBeUndefined();
    expect(
      secondsBetween("2026-11-12T10:00:05Z", "2026-11-12T10:00:00Z"),
    ).toBeUndefined();
  });

  it("times a load, its job's wait for a worker and the sample's whole time", () => {
    const load: FoundryLoad = {
      id: "l1",
      createdAt: "2026-11-12T10:02:00Z",
      finishedAt: "2026-11-12T10:05:00Z",
      // Newest first: an extract an upload queued, then the load's own job.
      jobs: [
        {
          id: "j2",
          kind: "extract",
          createdAt: "2026-11-12T10:04:00Z",
          startedAt: "2026-11-12T10:04:30Z",
        },
        {
          id: "j1",
          kind: "load",
          createdAt: "2026-11-12T10:02:00Z",
          startedAt: "2026-11-12T10:02:04Z",
        },
      ],
    };
    expect(sampleLoadTiming(load, "2026-11-12T10:00:00Z")).toEqual({
      seconds: 180,
      queued_seconds: 4,
      total_seconds: 300,
    });
    // Without its database's connection time or jobs, only what it knows.
    expect(sampleLoadTiming({ ...load, jobs: [] }, undefined)).toEqual({
      seconds: 180,
      queued_seconds: undefined,
      total_seconds: undefined,
    });
  });

  it("times the first answer and the sample's whole time to it", () => {
    const question: FoundryQuestion = {
      id: "q1",
      createdAt: "2026-11-12T10:05:01Z",
      finishedAt: "2026-11-12T10:05:41Z",
    };
    expect(sampleAnswerTiming(question, "2026-11-12T10:00:00Z")).toEqual({
      seconds: 40,
      total_seconds: 341,
    });
  });
});

// While the load runs the tour says how long it usually takes, and holds a
// question until the load is ready: then it is asked once, its answer opening
// in Ask (src/web/areas/ontology/sample-tour.tsx).
describe("the sample tour's wait", () => {
  const start = "2026-11-24T10:00:00Z",
    at = (seconds: number) => Date.parse(start) + seconds * 1000;

  it("says the minutes left within the usual time, then that it is late, then slow", () => {
    expect(sampleLoadWait(undefined, at(0))).toEqual({ kind: "not_started" });
    expect(sampleLoadWait("soon", at(0))).toEqual({ kind: "not_started" });
    expect(sampleLoadWait(start, at(0))).toEqual({
      kind: "usual",
      minutes: SAMPLE_LOAD_MINUTES.usual,
    });
    expect(sampleLoadWait(start, at(70))).toEqual({
      kind: "usual",
      minutes: 4,
    });
    // Never "0 minutes left" while it is within its usual time.
    expect(sampleLoadWait(start, at(290))).toEqual({
      kind: "usual",
      minutes: 1,
    });
    // A clock behind Helix's reads as just started.
    expect(sampleLoadWait(start, at(-30))).toEqual({
      kind: "usual",
      minutes: SAMPLE_LOAD_MINUTES.usual,
    });
    expect(sampleLoadWait(start, at(SAMPLE_LOAD_MINUTES.usual * 60))).toEqual({
      kind: "late",
    });
    expect(sampleLoadWait(start, at(SAMPLE_LOAD_MINUTES.most * 60))).toEqual({
      kind: "slow",
    });
  });

  it("reads a held question back from storage, trusting nothing", () => {
    expect(heldQuestionKey("ws_1")).toBe("foundry.sample.question.v1:ws_1");
    expect(
      parseHeldQuestion('{"question":" Who renews? ","clientToken":"t1"}'),
    ).toEqual({ question: "Who renews?", clientToken: "t1" });
    for (const raw of [
      null,
      "",
      "not json",
      "null",
      '"Who renews?"',
      '{"question":"  ","clientToken":"t1"}',
      '{"question":"Who renews?"}',
      '{"question":"Who renews?","clientToken":""}',
      '{"question":7,"clientToken":"t1"}',
    ])
      expect(parseHeldQuestion(raw), String(raw)).toBeUndefined();
  });

  const held = { question: "Which renewals are at risk?", clientToken: "h1" };
  const base = {
    loaded: true,
    questions: 0,
    suggestion: "Which accounts renew next?",
    clientToken: "t1",
  };

  it("waits for the load, and for a read of its questions that has ended", () => {
    expect(tourFirstAsk({ ...base, held, loaded: false })).toEqual({
      kind: "wait",
    });
    expect(tourFirstAsk({ ...base, held, questions: undefined })).toEqual({
      kind: "wait",
    });
  });

  it("asks the held question first, as the tour's when there is none yet", () => {
    expect(tourFirstAsk({ ...base, held })).toEqual({
      kind: "ask",
      question: held.question,
      clientToken: "h1",
      held: true,
      first: true,
    });
    // An earlier page may have asked it and not lived to forget it: its
    // client token asks it once.
    expect(tourFirstAsk({ ...base, held, questions: 1 })).toEqual({
      kind: "ask",
      question: held.question,
      clientToken: "h1",
      held: true,
      first: false,
    });
  });

  it("asks the draft's first question when nothing is held and nothing was asked", () => {
    expect(tourFirstAsk(base)).toEqual({
      kind: "ask",
      question: base.suggestion,
      clientToken: "t1",
      held: false,
      first: true,
    });
    expect(tourFirstAsk({ ...base, questions: 2 })).toEqual({ kind: "none" });
    expect(tourFirstAsk({ ...base, suggestion: undefined })).toEqual({
      kind: "none",
    });
  });
});

// The planted golden set (plan §14), local/acme/eval, which
// scripts/sample-company.mjs --plant writes beside the shipped sample and
// never into it.
describe("the planted golden set", () => {
  const EVAL = join(ROOT, "local", "acme", "eval");
  const read = (name: string) => readFileSync(join(EVAL, name), "utf8");
  const ANCHOR = read("anchor.sql");
  const WEEK = read("anchor+7d.sql");
  const planted = JSON.parse(read("planted.json")) as {
    anchor: string;
    plants: { anchor: Record<string, any>; "anchor+7d": Record<string, any> };
  };
  const at = (sql: string) => (name: string) => tableIn(sql, name);
  const a = at(ANCHOR),
    w = at(WEEK);
  const num = (v: unknown) => Number(v);
  const sum = (xs: number[]) => xs.reduce((n, x) => n + x, 0);
  const days = (s: string, n: number) =>
    new Date(Date.parse(s.slice(0, 10)) + n * 86_400_000)
      .toISOString()
      .slice(0, 10);
  const window = (k: number) => [
    days(planted.anchor, -30 * (k + 1)),
    days(planted.anchor, -30 * k),
  ];
  const inWindow = (day: unknown, k: number) =>
    String(day).slice(0, 10) >= window(k)[0]! && String(day) < window(k)[1]!;

  it("is as of the shipped sample's day", () => {
    expect(planted.anchor).toBe("2026-10-27");
    expect(
      readFileSync(join(ROOT, "scripts", "sample-company.mjs"), "utf8"),
    ).toContain('const TODAY = "2026-10-27"');
  });

  it("is what the generator writes", () => {
    execFileSync(
      process.execPath,
      [join(ROOT, "scripts", "sample-company.mjs"), "--plant", "--check"],
      { stdio: "pipe" },
    );
    execFileSync(
      process.execPath,
      [join(ROOT, "scripts", "sample-company.mjs"), "--check"],
      { stdio: "pipe" },
    );
  }, 60_000);

  it("leaves every plant out of the shipped sample", () => {
    expect(SQL).not.toContain("contacts_extra");
    const invoices = table("invoices");
    expect(invoices.filter((v) => v.subscription_id === null)).toHaveLength(0);
    expect(invoices.filter((v) => v.status === "overdue")).toHaveLength(3);
    expect(
      table("support_tickets").filter(
        (t) =>
          t.closed_at !== null && String(t.closed_at) < String(t.opened_at),
      ),
    ).toHaveLength(0);
    expect(table("accounts")).toHaveLength(40);
    expect(table("product_usage").some((u) => u.month === "2026-09")).toBe(
      true,
    );
    // Neither the long ticket history nor the long subscription history.
    expect(
      Math.min(
        ...table("support_tickets").map((t) => Date.parse(String(t.opened_at))),
      ),
    ).toBeGreaterThan(Date.parse("2025-10-31"));
    expect(table("subscriptions").every((s) => !("segment" in s))).toBe(true);
  });

  it("holds the plants, in the anchor's tables and not the shipped ones", () => {
    expect(a("accounts")).toHaveLength(120);
    expect(a("contacts_extra")).toHaveLength(100);
    const created = [...ANCHOR.matchAll(/CREATE TABLE (\w+) \(/g)].map(
      (m) => m[1],
    );
    expect(created).toEqual([
      "accounts",
      "contacts",
      "contacts_extra",
      "subscriptions",
      "invoices",
      "support_tickets",
      "product_usage",
    ]);
    const p = planted.plants.anchor;

    // P1: one subscription holds 38% of invoice amounts.
    const invoices = a("invoices");
    const total = sum(invoices.map((v) => num(v.amount_usd)));
    const by = new Map<string, number>();
    for (const v of invoices)
      if (v.subscription_id !== null)
        by.set(
          String(v.subscription_id),
          (by.get(String(v.subscription_id)) ?? 0) + num(v.amount_usd),
        );
    const [top, topAmount] = [...by.entries()].sort((x, y) => y[1] - x[1])[0]!;
    expect(top).toBe(p.P1.subscription_id);
    expect(topAmount / total).toBeCloseTo(0.38, 3);
    expect(topAmount / total).toBeCloseTo(p.P1.share_of_all_invoice_amount, 3);

    // P2 and P7: a rise in one 30-day window, all of it in one segment.
    const overdue = [3, 2, 1, 0].map(
      (k) =>
        invoices.filter(
          (v) => v.status === "overdue" && inWindow(v.issued_on, k),
        ).length,
    );
    expect(overdue).toEqual([150, 150, 150, 240]);
    expect(p.P2.windows.map((x: { overdue: number }) => x.overdue)).toEqual([
      240, 150, 150, 150,
    ]);
    const subs = a("subscriptions");
    const ended = (k: number, segment: string) =>
      subs.filter(
        (s) =>
          s.ended_on !== null &&
          inWindow(s.ended_on, k) &&
          s.segment === segment,
      ).length;
    expect([3, 2, 1].map((k) => ended(k, "SMB"))).toEqual([40, 40, 40]);
    expect(ended(0, "SMB")).toBe(110);
    for (const g of ["Mid-market", "Enterprise"])
      expect(new Set([3, 2, 1, 0].map((k) => ended(k, g))).size).toBe(1);

    // P3: Enterprise's share of the accounts a load holds (the table's and the
    // CRM file's 30 with no segment), a week on, up 15 points.
    const share = (rows: Row[]) =>
      rows.filter((x) => x.segment === "Enterprise").length / rows.length;
    const loaded = (rows: Row[]) =>
      rows.filter((x) => x.segment === "Enterprise").length /
      (rows.length + 30);
    expect(loaded(w("accounts")) - loaded(a("accounts"))).toBeCloseTo(
      0.15,
      2,
    );
    expect(p.P3.enterprise_share).toBeCloseTo(share(a("accounts")), 4);
    expect(planted.plants["anchor+7d"].P3.enterprise_share).toBeCloseTo(
      share(w("accounts")),
      4,
    );

    // P4: tickets closed before they opened, 6 and then 24.
    const broken = (rows: Row[]) =>
      rows.filter(
        (t) =>
          t.closed_at !== null && String(t.closed_at) < String(t.opened_at),
      ).length;
    expect([
      broken(a("support_tickets")),
      broken(w("support_tickets")),
    ]).toEqual([6, 24]);

    // P5: usage stops in September: its newest month ended within 30 days of
    // the anchor, and more than 30 days before a week on.
    const newestUsage = (rows: Row[]) =>
      rows
        .map((u) => String(u.month))
        .sort()
        .at(-1);
    expect(newestUsage(a("product_usage"))).toBe("2026-09");
    expect(newestUsage(w("product_usage"))).toBe("2026-09");
    expect(p.P5.days_before_anchor_from_month_end).toBe(27);
    expect(p.P5.days_before_week_on_from_month_end).toBe(34);

    // P8: renewal_due is the rule: not canceled, term ends within 90 days.
    const due = subs
      .filter(
        (s) =>
          s.status !== "canceled" &&
          s.current_term_end !== null &&
          String(s.current_term_end) <= days(planted.anchor, 90),
      )
      .map((s) => s.subscription_id);
    expect(due).toEqual(p.P8.renewal_due_ids);

    // P11: 30 accounts the table file alone states.
    const crm = read("crm_accounts.csv").trim().split("\n").slice(1);
    const ids = new Set(a("accounts").map((x) => x.account_id));
    expect(crm.filter((l) => !ids.has(l.split(",")[0]!))).toHaveLength(30);
    expect(crm).toHaveLength(150);

    // P12: invoices lacking a subscription, a quarter of them.
    const lacking = invoices.filter((v) => v.subscription_id === null).length;
    expect(lacking / invoices.length).toBeCloseTo(p.P12.share, 4);
    expect(lacking / invoices.length).toBeGreaterThan(0.2);

    // P13: one account holds a quarter of the contacts.
    const contacts = a("contacts");
    const per = new Map<string, number>();
    for (const c of contacts)
      per.set(String(c.account_id), (per.get(String(c.account_id)) ?? 0) + 1);
    const hub = Math.max(...per.values());
    expect(hub / contacts.length).toBeCloseTo(0.25, 2);
    expect(per.size).toBeGreaterThanOrEqual(20);

    // P6: the week's version adds contacts_extra, which the files don't change.
    expect(w("contacts_extra")).toEqual(a("contacts_extra"));
    expect(p.P6.contacts_after_v2 - p.P6.contacts_before).toBe(100);

    // P14: tickets a month, +25% a year since 2023-01.
    const monthly = (rows: Row[], prop: string) => {
      const out: Record<string, number> = {};
      for (const r of rows) {
        const m = String(r[prop]).slice(0, 7);
        out[m] = (out[m] ?? 0) + 1;
      }
      return out;
    };
    const tickets = monthly(a("support_tickets"), "opened_at");
    for (const [m, n] of Object.entries(p.P14.monthly))
      expect(tickets[m]).toBe(n);
    const series = Object.entries(p.P14.monthly as Record<string, number>)
      .filter(([m]) => m >= "2023-01")
      .map(([, n]) => Math.log(n));
    const meanX = (series.length - 1) / 2,
      meanY = sum(series) / series.length;
    const slope =
      sum(series.map((y, i) => (i - meanX) * (y - meanY))) /
      sum(series.map((_, i) => (i - meanX) ** 2));
    expect(Math.exp(slope * 12) - 1).toBeCloseTo(0.25, 1);

    // P16: subscriptions started a month, the last three complete months +40%.
    const starts = monthly(subs, "started_on");
    for (const [m, n] of Object.entries(p.P16.monthly))
      expect(starts[m]).toBe(n);
    for (const { ratio } of p.P16.last_three_complete_months)
      expect(ratio).toBeGreaterThan(1.3);
  });

  it("has a week's version of its own", () => {
    for (const name of ["eval-v1.json", "eval-v2.json"]) {
      const bundle = JSON.parse(read(name)) as {
        ontology_toml: string;
        mappings_toml: string;
      };
      expect(bundle.ontology_toml).toMatch(/plan = "string"/);
      expect(bundle.mappings_toml).toContain("{{table:crm_accounts}}");
      expect(bundle.mappings_toml.includes("{{table:contacts_extra}}")).toBe(
        name === "eval-v2.json",
      );
    }
  });
});
