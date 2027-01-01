import type {
  FoundryLimits,
  FoundryUsageDay,
  FoundryUsageResponse,
} from "../../src/shared/wfe";
import { ok, type MockRoute } from "../http";
import {
  config,
  isReply,
  membership,
  onReset,
  LOCAL_TOKEN,
  PROD_STAMP,
} from "../state";
import { aiAllowance } from "../allowance";
import { deepReadUsage } from "./documents";
import { monthSpend, monthSpendDays } from "./loads";
import { ASK_LIMITS, spend, spendDays } from "./questions";
import { assessmentSpend } from "./workflows";

// How much of the AI its plan includes the workspace has used
// (../allowance.ts), and its AI spend this UTC month by task, as the
// backend's GetFoundryUsage serves them, the spend from the other routes' in-memory state: loads'
// spend (./loads.ts, $100 a month, or prod's $50), API sources' extraction no person
// started (none here; part of loads' spend, so the total counts it once),
// and questions'
// settled spend and reservations (./questions.ts, $30, or prod's $15), and
// review advice's (none: ../review-advice.ts is deterministic), and scanned
// PDFs read with AI (./documents.ts deepReadUsage, listed unless deep reads
// are off, in the total). Any member reads it.
// Loads' and questions' spend also comes by UTC day (loads by their jobs'
// creation, questions by their latest claim, the backend's charged_at, what
// the month spent before on its first day), and the response carries the
// backend's default fixed limits (LIMITS).
//
// `POST /__mock/config {"usageHistory": true}` (on under pnpm dev:mock, which
// sets MOCK_DOCUMENT_FIXTURES) gives the month's days before today some
// spend of loads and questions too, the same every day of a month: this
// route's alone, so the questions budget doesn't count it.

/** foundry.events.max_system_usd_per_workspace_month: $20. */
const API_SOURCES_CAP_MICROS = 20_000_000;
/** foundry.reviews.advise.monthly_usd: $10. The mock's advice spends nothing. */
const REVIEW_ADVICE_CAP_MICROS = 10_000_000;

/** A month's cap as the backend sends it: 0 where there is none (an install). */
const cap = (micros: number) => (LOCAL_TOKEN ? "0" : String(micros));

/**
 * The backend's hosted defaults (config.Defaults), with the mock's ask caps;
 * a self-hosted site shows none of them.
 */
export const LIMITS = {
  loadMaxUsdMicros: "20000000",
  questionMaxUsdMicros: String(ASK_LIMITS.questionUsdMicros),
  granteeQuestionsMonthlyUsdMicros: "10000000",
  textDocumentMaxBytes: String(1 << 20),
  tableDocumentMaxBytes: String(3 << 20),
  pdfDocumentMaxBytes: String(3 << 20),
  pdfMaxPages: 150,
  uploadedDocuments: 2000,
  documentSets: 20,
  connectorSetDocuments: 1000,
  syncedTableMaxRows: "2000000",
  syncedTableMaxBytes: String(2 * 1024 ** 3),
  syncsRunning: 2,
  apiSources: 20,
  apiSourceTokens: 10,
  generationTables: 200,
  generationsPerHour: 10,
  loadsKept: 5,
  questionsPerHour: LOCAL_TOKEN ? 0 : ASK_LIMITS.hourly,
  questionsRunning: ASK_LIMITS.concurrent,
  granteeQuestionsPerHour: 10,
} as const satisfies FoundryLimits;

type Knobs = { usageHistory?: boolean };
const knobs = config as typeof config & Knobs;
onReset(() => {
  if (process.env.MOCK_DOCUMENT_FIXTURES) knobs.usageHistory = true;
  else delete knobs.usageHistory;
});

/**
 * `usageHistory`'s spend on day `n` (1 to 31) of a month: loads two days in
 * three, questions every day, in micros.
 */
const history = (n: number) => ({
  loads: n % 3 === 0 ? 0 : (((n * 37) % 9) + 1) * 450_000,
  questions: (((n * 13) % 5) + 1) * 130_000,
});

export const usageRoutes: MockRoute[] = [
  {
    method: "GET",
    path: "/v1/workspaces/{workspaceId}/foundry/usage",
    handle: ({ params, principal: { user } }) => {
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      const at = new Date(),
        start = new Date(Date.UTC(at.getUTCFullYear(), at.getUTCMonth(), 1)),
        resets = new Date(
          Date.UTC(at.getUTCFullYear(), at.getUTCMonth() + 1, 1),
        ),
        loadDays = monthSpendDays(m.workspaceId),
        questionDays = spendDays(m.workspaceId);
      // usageHistory's spend, before today.
      const past = { loads: 0, questions: 0 };
      if (knobs.usageHistory)
        for (let n = 1; n < at.getUTCDate(); n++) {
          const day = new Date(
              Date.UTC(at.getUTCFullYear(), at.getUTCMonth(), n),
            )
              .toISOString()
              .slice(0, 10),
            h = history(n);
          loadDays.set(day, (loadDays.get(day) || 0) + h.loads);
          questionDays.set(day, (questionDays.get(day) || 0) + h.questions);
          past.loads += h.loads;
          past.questions += h.questions;
        }
      const loads = monthSpend(m.workspaceId) + past.loads,
        questions = spend(m.workspaceId),
        questionsSpent = questions.spent + past.questions,
        assessed = assessmentSpend(m.workspaceId),
        deep = deepReadUsage(m.workspaceId);
      const days: FoundryUsageDay[] = [
        ...[...loadDays].map(([day, micros]) => ({
          day,
          task: "FOUNDRY_USAGE_TASK_LOADS" as const,
          micros,
        })),
        ...[...questionDays].map(([day, micros]) => ({
          day,
          task: "FOUNDRY_USAGE_TASK_QUESTIONS" as const,
          micros,
        })),
      ]
        .filter((d) => d.micros > 0)
        // Oldest first, loads before questions on a day.
        .sort(
          (a, b) => a.day.localeCompare(b.day) || a.task.localeCompare(b.task),
        )
        .map((d) => ({
          day: `${d.day}T00:00:00Z`,
          task: d.task,
          spentUsdMicros: String(d.micros),
        }));
      return ok({
        usage: {
          monthStart: start.toISOString(),
          resetsAt: resets.toISOString(),
          totalUsdMicros: String(
            loads +
              questionsSpent +
              assessed +
              Number(deep?.spentUsdMicros ?? 0),
          ),
          tasks: [
            {
              task: "FOUNDRY_USAGE_TASK_LOADS",
              spentUsdMicros: String(loads),
              reservedUsdMicros: "0",
              capUsdMicros: cap(PROD_STAMP ? 50_000_000 : 100_000_000),
            },
            {
              task: "FOUNDRY_USAGE_TASK_API_SOURCES",
              spentUsdMicros: "0",
              reservedUsdMicros: "0",
              capUsdMicros: cap(API_SOURCES_CAP_MICROS),
            },
            {
              task: "FOUNDRY_USAGE_TASK_QUESTIONS",
              spentUsdMicros: String(questionsSpent),
              reservedUsdMicros: String(questions.reserved),
              capUsdMicros: cap(PROD_STAMP ? 15_000_000 : 30_000_000),
            },
            {
              task: "FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS",
              spentUsdMicros: String(assessed),
              reservedUsdMicros: "0",
              capUsdMicros: cap(20_000_000),
            },
            {
              task: "FOUNDRY_USAGE_TASK_REVIEW_ADVICE",
              spentUsdMicros: "0",
              reservedUsdMicros: "0",
              capUsdMicros: cap(REVIEW_ADVICE_CAP_MICROS),
            },
            ...(deep ? [deep] : []),
          ],
          days,
        },
        limits: LIMITS,
        ai: aiAllowance(m.workspaceId),
      } satisfies FoundryUsageResponse);
    },
  },
];
