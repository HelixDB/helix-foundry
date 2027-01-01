import type {
  FoundryAIAllowance,
  FoundryAIWork,
  FoundryUsageResponse,
} from "../../../shared/wfe";
import { api } from "../../api";
import { planDay, type PlanSummary } from "./plan";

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

/**
 * Whether the WFE says how much AI the workspace has used, or that it can't
 * be read: neither before the day it decides what runs, nor for a workspace
 * whose plan ended before it had any, which has no page to say it on.
 *
 * @example
 * saysAiUsed({ limits: {} }); // false
 */
export const saysAiUsed = (usage?: FoundryUsageResponse) =>
  !!usage?.ai || !!usage?.aiUnread;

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

/** When it starts over, or "" when nothing says it will. */
const resetDay = ({ resetsAt }: FoundryAIAllowance) => {
  const at = new Date(resetsAt || NaN);
  return Number.isNaN(at.getTime()) ? "" : planDay(at);
};

/** Thousandths as a whole percent. Only 1000 is 100: 999 is 99. */
const whole = (permille: number) =>
  permille < 1000 ? Math.min(99, Math.round(permille / 10)) : 100;

/** `percent` of `permille` in words: what is used is never "0%". */
const said = (permille: number, percent: number) =>
  permille > 0 && permille < 10 ? "under 1%" : `${percent}%`;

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
    resets = resetDay(ai),
    shares = (ai.shares || []).map((s) => ({
      work:
        s.work && s.work in WORK
          ? s.work
          : ("FOUNDRY_AI_WORK_UNSPECIFIED" as const),
      permille: s.usedPermille || 0,
      percent: Math.floor((s.usedPermille || 0) / 10),
    }));
  // Rounded down, the parts leave a few percent of the whole: one each to
  // those that lost the most, so they add up to what the bar says.
  const left =
    whole(shares.reduce((n, s) => n + s.permille, 0)) -
    shares.reduce((n, s) => n + s.percent, 0);
  [...shares]
    .sort((a, b) => (b.permille % 10) - (a.permille % 10))
    .slice(0, Math.max(0, left))
    .forEach((s) => (s.percent += 1));
  return {
    title: trial ? "AI used in your trial" : "AI usage",
    until: trial
      ? trialEndsAt
        ? `Trial ends ${planDay(trialEndsAt)}`
        : ""
      : resets && `Resets ${resets}`,
    fill: used / 1000,
    used: said(used, whole(used)),
    usedUp: !!ai.usedUp,
    ownKey: !!ai.ownKey,
    shares: shares.map(({ work, permille, percent }) => ({
      work,
      ...WORK[work],
      // A kind of work listed used something, were it under a thousandth.
      used: said(permille || 1, percent),
    })),
  };
}

// What the WFE's words for it start with (backend/workspace/allowance/words.go,
// which tests/unit/workspace-usage.test.ts holds these to).
const USED_FOR_PERIOD = "This workspace has used its AI for this period",
  USED_IN_TRIAL = "This workspace has used the AI in its trial",
  HAVE_STOPPED =
    ", so questions, Founder, loads, drafts and agents have stopped.",
  // A load's, while something is left: it goes on by itself.
  TOO_LITTLE = "What is left of this workspace's AI is too little";

/**
 * Whether `error`, why work failed or waits, is that the workspace's AI ran
 * out: work is stopped with the same words its refusals have, and no other
 * sign (allowance.Stopped).
 *
 * @example
 * stoppedByAllowance("This workspace has used the AI in its trial, so …"); // true
 * stoppedByAllowance("The load reached its spending cap."); // false
 */
export const stoppedByAllowance = (error?: string | null) =>
  [USED_FOR_PERIOD, USED_IN_TRIAL, TOO_LITTLE].some((w) =>
    error?.startsWith(w),
  );

/** Whether `error` is that what is left is too little, not that none is. */
export const tooLittleLeft = (error: string) => error.startsWith(TOO_LITTLE);

/**
 * What a workspace on `plan` whose AI is used up says to `role`: what has
 * stopped, when it starts again and what they can do, as the WFE's refusals
 * say it (allowance.UsedUp.Words).
 *
 * @example
 * usedUpText({ usedUp: true, resetsAt: "2027-01-14T09:00:00Z" }, { state: "renewing", tier: "pro", periodEnd: null, next: null }, "owner");
 * // "This workspace has used its AI for this period, so questions, Founder, loads, drafts and agents have stopped.
 * //  It resets on 14 January. To go on now, upgrade to Max or add your own model key."
 */
export function usedUpText(
  ai: FoundryAIAllowance,
  plan: Exclude<PlanSummary, { state: "ended" }>,
  role: "owner" | "admin" | "member",
): string {
  const trial = plan.state === "trial",
    tier = "tier" in plan ? plan.tier : undefined,
    resets = resetDay(ai),
    can = [
      trial
        ? "add a card"
        : !tier
          ? "upgrade to Pro"
          : tier === "pro" && "upgrade to Max",
      // A plan that is sold lets its workspace bring a model key.
      (trial || tier) &&
        {
          owner: "add your own model key",
          admin: "ask an owner to add a model key",
          member: "add a model key",
        }[role],
    ].filter(Boolean);
  return [
    trial
      ? `${USED_IN_TRIAL}${HAVE_STOPPED}`
      : `${USED_FOR_PERIOD}${HAVE_STOPPED}`,
    !trial && resets && `It resets on ${resets}.`,
    `${role === "member" ? "An owner can" : "To go on now,"} ${can.join(" or ")}.`,
  ]
    .filter(Boolean)
    .join(" ");
}

/** The kind of work a refused call asked for, for analytics. */
export type AskedWork = "questions" | "founder" | "loads" | "drafts";

/**
 * The kind of AI work the WFE route at `path` starts.
 *
 * @example
 * workOf("/v1/workspaces/w/foundry/ontologies/o/questions"); // "questions"
 * workOf("/v1/workspaces/w/foundry/ontologies/o/plans:propose"); // "drafts"
 */
export const workOf = (path: string): AskedWork =>
  /\/questions$/.test(path)
    ? "questions"
    : /\/foundry\/(agent|company-research)\b/.test(path)
      ? "founder"
      : /\/loads\b|:deep-read$/.test(path)
        ? "loads"
        : "drafts";
