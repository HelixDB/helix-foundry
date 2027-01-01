import type {
  FoundryAIAllowance,
  FoundryAIWork,
  FoundryUsageResponse,
} from "../../../shared/wfe";
import { api } from "../../api";

// How much of the AI its plan includes the workspace has used, for
// Settings › Usage, Observability and Plan, beside the fixed limits
// Settings › Limits reads (limits.ts): the backend's GetFoundryUsage. It is
// a share, never an amount: the WFE sends none. Kept briefly, since work
// uses it while a page is open.

export const usageKey = (workspaceId: string) => [workspaceId, "foundry-usage"];
export const usageQuery = (workspaceId: string) => ({
  queryKey: usageKey(workspaceId),
  queryFn: () =>
    api<FoundryUsageResponse>(
      `/v1/workspaces/${encodeURIComponent(workspaceId)}/foundry/usage`,
    ),
  staleTime: 15_000,
});

/** Each kind of work, and what it is. */
const WORK: Record<FoundryAIWork, { label: string; hint?: string }> = {
  FOUNDRY_AI_WORK_LOADS: {
    label: "Loads",
    hint: "Reading documents into your ontologies",
  },
  FOUNDRY_AI_WORK_QUESTIONS: {
    label: "Questions",
    hint: "Answering what people and their agents ask of the data",
  },
  FOUNDRY_AI_WORK_FOUNDER: {
    label: "Founder",
    hint: "Founder’s own replies",
  },
  FOUNDRY_AI_WORK_AGENTS: {
    label: "Agents",
    hint: "Your Foundry agents’ runs",
  },
  FOUNDRY_AI_WORK_DRAFTS: {
    label: "Drafts",
    hint: "Writing and changing ontologies",
  },
  FOUNDRY_AI_WORK_CHECKS: {
    label: "Checks",
    hint: "Assessing runs and suggesting review choices",
  },
  FOUNDRY_AI_WORK_UNSPECIFIED: { label: "Other work" },
};

/** What the pages say of the AI a workspace has used. */
export type AiUsage = {
  // "AI usage", or "AI used in your trial".
  title: string;
  // "Resets 14 January", "Trial ends 14 January", or "" when nothing says
  // it starts over.
  until: string;
  // 0 to 1.
  fill: number;
  // "62%", or "under 1%".
  used: string;
  // New work on Helix's key is refused.
  usedUp: boolean;
  // Work runs on the workspace's own model key, which isn't counted.
  ownKey: boolean;
  // Each kind of work's part of the whole, the largest first; together,
  // `used`.
  shares: { work: FoundryAIWork; label: string; hint?: string; used: string }[];
};

/** A day as the WFE's refusals write it, in UTC: "14 January". */
const day = (at: Date) =>
  at.toLocaleDateString("en-GB", {
    day: "numeric",
    month: "long",
    timeZone: "UTC",
  });

/** Thousandths as a percent. Only 1000 is 100%: 99.9% is "99%". */
const percent = (permille: number) =>
  permille > 0 && permille < 10
    ? "under 1%"
    : `${permille < 1000 ? Math.min(99, Math.round(permille / 10)) : 100}%`;

/**
 * `ai` in words, with the day its trial ends (the plan's, which `ai` doesn't
 * say).
 *
 * @example
 * aiUsage({
 *   usedPermille: 620,
 *   resetsAt: "2027-01-14T09:00:00Z",
 *   period: "FOUNDRY_AI_PERIOD_BILLING",
 *   shares: [{ work: "FOUNDRY_AI_WORK_LOADS", usedPermille: 616 }, { work: "FOUNDRY_AI_WORK_DRAFTS", usedPermille: 4 }],
 * });
 * // { title: "AI usage", until: "Resets 14 January", fill: 0.62, used: "62%", usedUp: false, ownKey: false,
 * //   shares: [{ work: "FOUNDRY_AI_WORK_LOADS", label: "Loads", hint: "…", used: "62%" },
 * //     { work: "FOUNDRY_AI_WORK_DRAFTS", label: "Drafts", hint: "…", used: "under 1%" }] }
 */
export function aiUsage(
  ai: FoundryAIAllowance,
  trialEndsAt?: Date | null,
): AiUsage {
  const used = Math.min(1000, Math.max(0, ai.usedPermille || 0)),
    trial = ai.period === "FOUNDRY_AI_PERIOD_TRIAL",
    resets = new Date(ai.resetsAt || NaN);
  return {
    title: trial ? "AI used in your trial" : "AI usage",
    until: trial
      ? trialEndsAt
        ? `Trial ends ${day(trialEndsAt)}`
        : ""
      : Number.isNaN(resets.getTime())
        ? ""
        : `Resets ${day(resets)}`,
    fill: used / 1000,
    used: percent(used),
    usedUp: !!ai.usedUp,
    ownKey: !!ai.ownKey,
    shares: (ai.shares || []).map(({ work, usedPermille }) => {
      const known = work && work in WORK ? work : "FOUNDRY_AI_WORK_UNSPECIFIED";
      return {
        work: known,
        ...WORK[known],
        // A kind of work listed used something, were it under a thousandth.
        used: usedPermille ? percent(usedPermille) : "under 1%",
      };
    }),
  };
}
