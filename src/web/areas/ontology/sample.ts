import { LOCAL } from "../../../shared/deployment";
import type {
  Connector,
  ConnectorConfig,
  FoundryDocumentSet,
  FoundryLoad,
  FoundryQuestion,
} from "../../../shared/wfe";
import type { SampleTiming } from "../../analytics";
import { ontologyPaths } from "./paths";

// Acme Corp's documents: three contracts as PDFs, call notes, a support
// escalation, an incident report and the price list.
const DOCUMENTS = [
  "Acme Corp plans and pricing 2026.md",
  "Pinecrest Home Health order form.pdf",
  "Halvorsen Freight master agreement.pdf",
  "Brightmoor Facilities order form.pdf",
  "Pinecrest QBR 2026-09-15.md",
  "Halvorsen expansion call 2026-10-06.md",
  "Brightmoor renewal call 2026-10-21.md",
  "Sable Solar escalation 2026-10-08.md",
  "Incident report 2026-10-07 dispatch sync.md",
] as const;

/**
 * The sample company onboarding links to under its two cards
 * (./new-ontology.tsx):
 * Acme Corp, a made-up field-service software company, as its own records
 * hold it. scripts/sample-company.mjs writes its documents into public/,
 * served at `base`, and its tables into local/acme/acme.sql.
 *
 * Its own page (./sample-tour.tsx) connects its database (`database.host`:
 * a local install's acme-db, local/compose.yaml, or the stamp's own) as a
 * PostgreSQL database, uploads the `documents` into a set named
 * `set.name`, and creates `ontology` toward `goal` on the sample's
 * ready-made draft (GenerateOntologyRequest's `sample`, `id`;
 * backend/onboarding/sample/acme.json).
 */
export const SAMPLE = {
  id: "acme",
  base: "/samples/acme/",
  ontology: "Acme Corp customers",
  set: {
    name: "Acme Corp sample",
    // The ontology agent reads it.
    description:
      "Acme Corp, a made-up field-service scheduling software company, as of 27 October 2026: its customer accounts, contacts, subscriptions, invoices, support tickets and monthly product usage as tables, with three customer contracts, call notes, a support escalation, an incident report and its price list.",
  },
  goal: "Understand Acme Corp's customers: each account with its people, plan and subscription, contract terms, invoices, support tickets, usage and what was said on calls, so we can see which renewals are at risk, what we have promised, and what we owe.",
  database: {
    name: "Acme Corp",
    // Per build: next.config.ts.
    host: process.env.NEXT_PUBLIC_SAMPLE_DB_HOST ?? "",
    // Its read-only login, public: the data is made up, and a stamp's
    // database lets in only the stamp's own connectors.
    login: {
      port: 5432,
      database: "acme",
      user: "acme_reader",
      password: "acme",
    },
    tables: [
      "accounts",
      "contacts",
      "subscriptions",
      "invoices",
      "support_tickets",
      "product_usage",
    ],
  },
  documents: DOCUMENTS,
} as const;

// The ontology a page of the app has open: its own pages, the Explorer's and
// Ask's.
const OPEN_ONTOLOGY = /^\/(?:ontology|explore|ask)\/([^/]+)/;

/**
 * Whether what `pathname` shows is the sample's, `sampleId` being its
 * ontology and `ontologies` how many the workspace has: anything while it is
 * the only one, else its own pages and the sample's page. Never the page making
 * a new ontology, which is the workspace's own.
 *
 * @example
 * sampleInView("/data", "o1", 1); // true
 * sampleInView("/data", "o1", 2); // false
 * sampleInView("/explore/o1/records", "o1", 2); // true
 * sampleInView("/ontology/new", "o1", 1); // false
 */
export const sampleInView = (
  pathname: string,
  sampleId: string,
  ontologies: number,
) =>
  pathname !== ontologyPaths.newOntology() &&
  (ontologies === 1 ||
    pathname === ontologyPaths.sampleTour() ||
    OPEN_ONTOLOGY.exec(pathname)?.[1] === encodeURIComponent(sampleId));

/**
 * Whether a connector is the sample's database, by what it connects to: it can
 * be renamed, and someone's own database may be called Acme Corp. A build with
 * no sample database (`database.host` empty) has none. With the set
 * (isSampleSet), it is left out of what an ontology of the user's own can draft
 * from; only the sample's own ontology (useSampleOntology) draws on them.
 *
 * @example
 * // With NEXT_PUBLIC_SAMPLE_DB_HOST=db.example:
 * const postgres = { host: "db.example", port: 5432, database: "acme", user: "acme_reader" };
 * isSampleConnector({ id: "c1", kind: "postgres", name: "Renamed", config: { postgres } }); // true
 * isSampleConnector({ id: "c2", kind: "postgres", name: "Acme Corp", config: { postgres: { ...postgres, host: "mine.example" } } }); // false
 */
export function isSampleConnector(c: Connector) {
  const { host, login } = SAMPLE.database,
    db = c.config && "postgres" in c.config ? c.config.postgres : undefined;
  return (
    !!host &&
    db?.host === host &&
    db.database === login.database &&
    db.user === login.user
  );
}

/**
 * Whether a document set is the one the sample's documents are uploaded into:
 * one people made (a connector's never is), by its name.
 *
 * @example
 * isSampleSet({ id: "s1", name: "Acme Corp sample" }); // true
 * isSampleSet({ id: "s2", name: "General" }); // false
 * isSampleSet({ id: "s3", name: "Acme Corp sample", connector: { connectorId: "c1" } }); // false
 */
export const isSampleSet = (s: FoundryDocumentSet) =>
  !s.connector && s.name === SAMPLE.set.name;

/**
 * Whole seconds from `from` to `to`, two of Helix's times (ISO): what the
 * sample's tour reports a step took (SampleTiming). Undefined when either is
 * missing or unreadable, or `to` comes first.
 *
 * @example
 * secondsBetween("2026-11-12T10:00:00Z", "2026-11-12T10:01:30.6Z"); // 91
 * secondsBetween("2026-11-12T10:00:00Z", null); // undefined
 */
export function secondsBetween(from?: string | null, to?: string | null) {
  const span = (Date.parse(to || "") - Date.parse(from || "")) / 1000;
  return Number.isFinite(span) && span >= 0 ? Math.round(span) : undefined;
}

/**
 * How the sample's load went, as sample_loaded reports it once a read sees
 * the load end (src/web/analytics.ts jobSeen): how long it took, how long its
 * load job waited for a worker before its first attempt, and the sample's
 * whole time to then from `since`, when its database was connected.
 *
 * @example
 * sampleLoadTiming(
 *   { id: "l1", createdAt: "2026-11-12T10:02:00Z", finishedAt: "2026-11-12T10:05:00Z",
 *     jobs: [{ id: "j1", kind: "load", createdAt: "2026-11-12T10:02:00Z", startedAt: "2026-11-12T10:02:04Z" }] },
 *   "2026-11-12T10:00:00Z",
 * ); // { seconds: 180, queued_seconds: 4, total_seconds: 300 }
 */
export function sampleLoadTiming(
  load: Pick<FoundryLoad, "createdAt" | "finishedAt"> & {
    jobs?: readonly {
      kind?: string;
      createdAt?: string | null;
      startedAt?: string | null;
    }[];
  },
  since?: string | null,
): SampleTiming {
  // Newest first: an extract an upload queues comes after the load's own job.
  const job = load.jobs?.findLast((j) => j.kind === "load");
  return {
    seconds: secondsBetween(load.createdAt, load.finishedAt),
    queued_seconds: secondsBetween(job?.createdAt, job?.startedAt),
    total_seconds: secondsBetween(since, load.finishedAt),
  };
}

/**
 * How the tour's first question went, as sample_answered reports it once a
 * read sees the question end: how long its answer took, and the sample's
 * whole time to then from `since`, when its database was connected.
 */
export function sampleAnswerTiming(
  question: Pick<FoundryQuestion, "createdAt" | "finishedAt">,
  since?: string | null,
): SampleTiming {
  return {
    seconds: secondsBetween(question.createdAt, question.finishedAt),
    total_seconds: secondsBetween(since, question.finishedAt),
  };
}

/**
 * The sample's database as a PostgreSQL connector's config. A local
 * acme-db has no TLS; a stamp's is an RDS whose certificate chains to
 * Amazon's RDS root for its region, which no system store holds, so the
 * connector trusts public/samples/rds-ca.pem (both stamps' regions) too.
 */
export async function sampleDatabaseConfig(): Promise<ConnectorConfig> {
  const { host, login } = SAMPLE.database;
  if (LOCAL) return { postgres: { host, ...login, disableTls: true } };
  const res = await fetch("/samples/rds-ca.pem");
  if (!res.ok)
    throw new Error("couldn’t read the sample database’s certificate");
  return { postgres: { host, ...login, ca: await res.text() } };
}

// ---------------------------------------------------------------- the wait

/**
 * How long the sample's load takes, in minutes, from Helix's times on the
 * hosted stamps (30 days to 2026-11-24): half are done within `usual`, nine
 * in ten within `most`; the queue adds almost nothing.
 */
export const SAMPLE_LOAD_MINUTES = { usual: 5, most: 8 } as const;

/** Where the sample's load is against its usual time (sampleLoadWait). */
export type SampleLoadWait =
  // No load yet: it starts once the data and the draft are in.
  | { kind: "not_started" }
  // Within its usual time: about `minutes` left, at least 1.
  | { kind: "usual"; minutes: number }
  // Past its usual time, within most loads'.
  | { kind: "late" }
  // Past most loads' time.
  | { kind: "slow" };

/**
 * Where the sample's load, created at `createdAt` (Helix's time), is at
 * `now` against SAMPLE_LOAD_MINUTES.
 *
 * @example
 * sampleLoadWait(undefined, 0); // { kind: "not_started" }
 * sampleLoadWait("2026-11-24T10:00:00Z", Date.parse("2026-11-24T10:01:10Z")); // { kind: "usual", minutes: 4 }
 * sampleLoadWait("2026-11-24T10:00:00Z", Date.parse("2026-11-24T10:06:00Z")); // { kind: "late" }
 * sampleLoadWait("2026-11-24T10:00:00Z", Date.parse("2026-11-24T10:09:00Z")); // { kind: "slow" }
 */
export function sampleLoadWait(
  createdAt: string | null | undefined,
  now: number,
): SampleLoadWait {
  const start = Date.parse(createdAt || "");
  if (!Number.isFinite(start)) return { kind: "not_started" };
  const minutes = Math.max(0, now - start) / 60_000;
  return minutes < SAMPLE_LOAD_MINUTES.usual
    ? {
        kind: "usual",
        minutes: Math.max(1, Math.round(SAMPLE_LOAD_MINUTES.usual - minutes)),
      }
    : minutes < SAMPLE_LOAD_MINUTES.most
      ? { kind: "late" }
      : { kind: "slow" };
}

/**
 * A question asked on the tour before its load is ready, held in this browser
 * (`heldQuestionKey`) until the load is: then it is the tour's first question,
 * asked with `clientToken`, so a page that asks it twice (a reload, another
 * tab) asks it once.
 */
export type HeldQuestion = { question: string; clientToken: string };

/** Where a workspace's held question is kept: one sample per workspace. */
export const heldQuestionKey = (ws: string) =>
  `foundry.sample.question.v1:${ws}`;

/**
 * A held question as stored, or undefined for anything else: storage is
 * read, not trusted.
 *
 * @example
 * parseHeldQuestion('{"question":" Who renews? ","clientToken":"t1"}'); // { question: "Who renews?", clientToken: "t1" }
 * parseHeldQuestion('{"question":"  ","clientToken":"t1"}'); // undefined
 * parseHeldQuestion("not json"); // undefined
 */
export function parseHeldQuestion(
  raw: string | null | undefined,
): HeldQuestion | undefined {
  let value: unknown;
  try {
    value = JSON.parse(raw || "");
  } catch {
    return undefined;
  }
  if (!value || typeof value !== "object") return undefined;
  const { question, clientToken } = value as Record<string, unknown>;
  return typeof question === "string" &&
    question.trim() &&
    typeof clientToken === "string" &&
    clientToken
    ? { question: question.trim(), clientToken }
    : undefined;
}

/** What the tour asks once its load is ready (tourFirstAsk). */
export type TourAsk =
  // Not yet: the load isn't ready, or its questions aren't read yet.
  | { kind: "wait" }
  // Ask `question` now: the held one (`held`), whose answer then opens in
  // Ask, else the draft's first suggestion, answered on the tour. `first`
  // when the ontology has no question yet: it is the tour's.
  | {
      kind: "ask";
      question: string;
      clientToken: string;
      held: boolean;
      first: boolean;
    }
  // Nothing: the ontology has its question, and nothing is held.
  | { kind: "none" };

/**
 * What the tour asks once its load is ready: a held question (asked again
 * with its client token even if a question exists, since an earlier page may
 * have asked it and not lived to forget it), else, on an ontology with no
 * question yet, the draft's first suggestion with `clientToken`.
 * `questions` is how many the ontology has, undefined until a read has ended.
 *
 * @example
 * tourFirstAsk({ loaded: false, questions: 0, suggestion: "Q?", clientToken: "t" }); // { kind: "wait" }
 * tourFirstAsk({ loaded: true, questions: 0, suggestion: "Q?", clientToken: "t" }); // { kind: "ask", question: "Q?", clientToken: "t", held: false, first: true }
 * tourFirstAsk({ loaded: true, questions: 1, suggestion: "Q?", clientToken: "t" }); // { kind: "none" }
 */
export function tourFirstAsk({
  loaded,
  questions,
  held,
  suggestion,
  clientToken,
}: {
  loaded: boolean;
  questions: number | undefined;
  held?: HeldQuestion;
  suggestion?: string;
  clientToken: string;
}): TourAsk {
  if (!loaded || questions === undefined) return { kind: "wait" };
  if (held) return { kind: "ask", ...held, held: true, first: !questions };
  if (questions || !suggestion) return { kind: "none" };
  return {
    kind: "ask",
    question: suggestion,
    clientToken,
    held: false,
    first: true,
  };
}
