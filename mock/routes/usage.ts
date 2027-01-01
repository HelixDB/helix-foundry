import type { FoundryLimits, FoundryUsageResponse } from "../../src/shared/wfe";
import { ok, type MockRoute } from "../http";
import { isReply, membership, LOCAL_TOKEN } from "../state";
import { aiAllowance } from "../allowance";
import { ASK_LIMITS } from "./questions";

// How much of the AI its plan includes the workspace has used
// (../allowance.ts) and the fixed limits every workspace has, as the
// backend's GetFoundryUsage serves them. Any member reads it. The backend
// also says what the month's work cost by task, which no page reads.

/**
 * The backend's hosted defaults (config.Defaults), with the mock's ask caps;
 * a self-hosted site shows none of them.
 */
export const LIMITS = {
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

export const usageRoutes: MockRoute[] = [
  {
    method: "GET",
    path: "/v1/workspaces/{workspaceId}/foundry/usage",
    handle: ({ params, principal: { user } }) => {
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      return ok({
        limits: LIMITS,
        ai: aiAllowance(m.workspaceId),
      } satisfies FoundryUsageResponse);
    },
  },
];
