import { isRecord } from "./json";

// A setup prepared for a company: what the new-ontology wizard would hold
// once its owner had answered it (what the company does, the research's
// questions with best guesses, a goal) and the sources to connect first.
// Helix writes one by hand, as a JSON file on its CDN named by an unguessable
// token (src/server/prepared-setup.ts). Whoever has the link reads it at
// /for/<token> (src/web/share/prepared-setup.tsx) and starts the wizard from
// it (/ontology/new?setup=<token>, src/web/areas/ontology/prepared.tsx).
//
// The file is data from outside the site: both sides read it through
// parsePreparedSetup, which takes a whole setup or none.

/** A source to connect first: a connector's catalog slug, or `documents`. */
export type PreparedSource = { kind: string; for: string };

export type PreparedSetup = {
  domain: string;
  companyName: string;
  /** One line: what the company could ask of its data. */
  lead: string;
  /** What the company does. */
  summary: string;
  questions: { question: string; bestGuess: string }[];
  goal: string;
  /** The ontology's name. */
  name: string;
  sources: PreparedSource[];
};

/** What reading a setup by its token gives. */
export type PreparedSetupRead =
  | { kind: "found"; setup: PreparedSetup }
  // No setup at this link: never one, or deleted.
  | { kind: "missing" }
  // The CDN didn't answer, or its file doesn't read.
  | { kind: "failed" };

/** The source that is uploaded documents, not a connector. */
export const DOCUMENTS = "documents";

/** The company's slug, then 20 base32 characters (100 bits). */
export const SETUP_TOKEN = /^(?=.{22,80}$)(?:[a-z0-9]+-)+[a-z2-7]{20}$/;

/** `/for/<token>`: the page a prepared setup is read at. */
export const preparedSetupPath = (token: string) => `/for/${token}`;

// The limits the wizard and the WFE's draft-goal hold each field to.
const LIMITS = {
  domain: 253,
  companyName: 120,
  lead: 300,
  summary: 600,
  question: 300,
  bestGuess: 500,
  goal: 2000,
  name: 100,
  for: 120,
} as const;
const MAX_QUESTIONS = 5,
  MAX_SOURCES = 6;

/** The items of `value`, each read by `read`; undefined when any doesn't read or there are more than `max`. */
function listOf<T>(
  value: unknown,
  max: number,
  read: (item: Record<string, unknown>) => T | undefined,
): T[] | undefined {
  if (!Array.isArray(value) || value.length > max) return undefined;
  const items = (value as unknown[]).map((item) =>
    isRecord(item) ? read(item) : undefined,
  );
  return items.every((item) => item !== undefined) ? items : undefined;
}

/**
 * A prepared setup's file, or undefined when any part of it is missing, not
 * text, blank or over its limit. Fields it doesn't know are left out.
 *
 * @example
 * parsePreparedSetup({ v: 1, domain: "globex.com", companyName: "Globex", lead: "Ask which orders are late.", summary: "Globex sells widgets.", questions: [], goal: "Which orders are late?", name: "Globex operations", sources: [{ kind: "postgres", for: "Orders" }] })?.companyName; // "Globex"
 * parsePreparedSetup({ v: 1 }); // undefined
 */
export function parsePreparedSetup(value: unknown): PreparedSetup | undefined {
  if (!isRecord(value) || value.v !== 1) return undefined;
  const text = (from: Record<string, unknown>, field: keyof typeof LIMITS) => {
    const v = from[field];
    return typeof v === "string" &&
      v.trim() !== "" &&
      [...v].length <= LIMITS[field]
      ? v.trim()
      : undefined;
  };
  const domain = text(value, "domain"),
    companyName = text(value, "companyName"),
    lead = text(value, "lead"),
    summary = text(value, "summary"),
    goal = text(value, "goal"),
    name = text(value, "name"),
    questions = listOf(value.questions, MAX_QUESTIONS, (q) => {
      const question = text(q, "question"),
        bestGuess = text(q, "bestGuess");
      return question && bestGuess ? { question, bestGuess } : undefined;
    }),
    sources = listOf(value.sources, MAX_SOURCES, (s) => {
      const reason = text(s, "for");
      return typeof s.kind === "string" &&
        /^[a-z0-9_]{1,40}$/.test(s.kind) &&
        reason
        ? { kind: s.kind, for: reason }
        : undefined;
    });
  return domain &&
    companyName &&
    lead &&
    summary &&
    goal &&
    name &&
    questions &&
    sources
    ? { domain, companyName, lead, summary, questions, goal, name, sources }
    : undefined;
}

/**
 * The questions a goal says the ontology must answer: its lines that end in
 * a question mark, without a list's marker.
 *
 * @example
 * goalQuestions("Ops uses this.\n- Which orders are late?\nLeave out test data."); // ["Which orders are late?"]
 */
export const goalQuestions = (goal: string): string[] =>
  goal
    .split("\n")
    .map((line) => line.trim().replace(/^(?:[-*•]|\d+[.)])\s+/, ""))
    .filter((line) => line.endsWith("?"));
