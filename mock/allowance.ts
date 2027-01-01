import type {
  FoundryAIAllowance,
  FoundryAIWork,
  FoundryUsageResponse,
  WorkspaceRole,
} from "../src/shared/wfe";
import { FOUNDRY_AI_ALLOWANCE_USED } from "../src/shared/wfe";
import type { MockReply, MockRequest } from "./http";
import { aiSource, foundryPrecondition } from "./routes/ai";
import { heldPlan, isFoundryPro } from "./routes/billing";
import { config, LOCAL_TOKEN, membership, isReply, onReset } from "./state";

// The AI a workspace's plan includes, as the backend's allowance.Meter and
// allowance.UsedUp.Words have it from the day it decides, which hosted here
// has come unless `{"aiAllowanceDecides": false}`. An install has none of it:
// no bar, no refusal.
//
// `POST /__mock/config {"aiUsedPermille": n}` is how much is used, in
// thousandths of the whole: 0 in tests, 620 under pnpm dev:mock, 1000 used
// up, null while the plan can't be read (`aiUnread`, and nothing refused). No
// work here moves it, as no amount is the site's to know; buying a plan, or
// another one, starts it again at 0. What follows from it is the
// workspace's own: its period and when it starts over are its plan's
// (./routes/billing.ts), and a provider of its own (./routes/ai.ts) is
// neither counted nor refused.
//
// Once it is used up, a person who asks for AI work is refused
// (allowanceRefusal), and work queued already stops or waits as the
// backend's does, each in its own route module, until there is more.

const knobs = config as typeof config & {
  aiUsedPermille?: number | null;
  aiAllowanceDecides?: boolean;
};
onReset(() => {
  delete knobs.aiAllowanceDecides;
  if (process.env.MOCK_DOCUMENT_FIXTURES) knobs.aiUsedPermille = 620;
  else delete knobs.aiUsedPermille;
});

/** Whether the AI plans include decides what runs (Billing.AllowanceDecides). */
export const allowanceDecides = () =>
  !LOCAL_TOKEN && knobs.aiAllowanceDecides !== false;

/** A plan was bought: what it includes is all there again. */
export const allowanceRenewed = () => void delete knobs.aiUsedPermille;

/** What each kind of work used, in hundredths of what is used. */
const WORK = [
  ["FOUNDRY_AI_WORK_LOADS", 46],
  ["FOUNDRY_AI_WORK_QUESTIONS", 25],
  ["FOUNDRY_AI_WORK_FOUNDER", 15],
  ["FOUNDRY_AI_WORK_DRAFTS", 8],
  ["FOUNDRY_AI_WORK_AGENTS", 5],
  ["FOUNDRY_AI_WORK_CHECKS", 1],
] as const satisfies (readonly [FoundryAIWork, number])[];

/** When the workspace's allowance lasts to, and what its plan is called then. */
function standing(workspaceId: string): {
  period: FoundryAIAllowance["period"];
  resetsAt?: string;
} {
  const plan = heldPlan(workspaceId),
    now = new Date();
  if (plan?.state === "paid")
    return {
      period: "FOUNDRY_AI_PERIOD_BILLING",
      // A plan that ends with its period never starts another.
      ...((!plan.cancelAtPeriodEnd || plan.next) && {
        resetsAt: plan.periodEnd,
      }),
    };
  if (plan?.state === "ended")
    return {
      period:
        plan.why.why === "FOUNDRY_PLAN_ENDED_WHY_TRIAL_OVER"
          ? "FOUNDRY_AI_PERIOD_TRIAL"
          : plan.why.why === "FOUNDRY_PLAN_ENDED_WHY_PAID_OVER"
            ? "FOUNDRY_AI_PERIOD_BILLING"
            : "FOUNDRY_AI_PERIOD_UNSPECIFIED",
    };
  if (plan && plan.startsAt <= now.getTime())
    return { period: "FOUNDRY_AI_PERIOD_TRIAL" };
  // Free's month, or what is left of it before a trial that is to start.
  const month = Date.UTC(now.getUTCFullYear(), now.getUTCMonth() + 1, 1);
  return {
    period: "FOUNDRY_AI_PERIOD_MONTH",
    resetsAt: new Date(Math.min(month, plan?.startsAt ?? month)).toISOString(),
  };
}

/**
 * How much of its AI the workspace has used, as GetFoundryUsage says it: no
 * `ai` where nothing limits it, or for one whose plan ended before it had any.
 */
export function aiUsage(
  workspaceId: string,
): Pick<FoundryUsageResponse, "ai" | "aiUnread"> {
  const used = knobs.aiUsedPermille === undefined ? 0 : knobs.aiUsedPermille,
    lasts = standing(workspaceId);
  if (!allowanceDecides()) return {};
  if (used === null) return { aiUnread: true };
  if (lasts.period === "FOUNDRY_AI_PERIOD_UNSPECIFIED") return {};
  const shares = WORK.map(([work, part]) => ({
    work,
    usedPermille: Math.floor((used * part) / 100),
  }));
  // What rounding down leaves goes a thousandth each to the largest.
  const left = used - shares.reduce((n, s) => n + s.usedPermille, 0);
  shares.slice(0, left).forEach((s) => (s.usedPermille += 1));
  return {
    ai: {
      usedPermille: used,
      usedUp: used >= 1000,
      ...lasts,
      shares: used ? shares : [],
      ownKey:
        aiSource(workspaceId) === "workspace" && isFoundryPro(workspaceId),
    },
  };
}

/** Whether new work on Helix's key is refused (Meter.NewWork). */
export const aiUsedUp = (workspaceId: string) =>
  aiSource(workspaceId) === "default" && !!aiUsage(workspaceId).ai?.usedUp;

/** Who reads that it is used up, by what they can do about it. */
type Reader = "restricted" | WorkspaceRole;

/** What has stopped, when it starts again and what the reader can do. */
export function usedUpWords(
  workspaceId: string,
  reader: Reader = "WORKSPACE_ROLE_MEMBER",
): string {
  const { period, resetsAt } = standing(workspaceId),
    resets =
      resetsAt &&
      new Date(resetsAt).toLocaleDateString("en-GB", {
        day: "numeric",
        month: "long",
        timeZone: "UTC",
      });
  if (reader === "restricted")
    return resets
      ? `Questions are paused here until ${resets}.`
      : "Questions are paused here.";
  const plan = heldPlan(workspaceId),
    trial = period === "FOUNDRY_AI_PERIOD_TRIAL",
    said = `This workspace has used ${trial ? "the AI in its trial" : "its AI for this period"}, so questions, Founder, loads, drafts and agents have stopped.${!trial && resets ? ` It resets on ${resets}.` : ""}`,
    owner = reader === "WORKSPACE_ROLE_OWNER",
    can = [
      ...(trial
        ? ["add a card"]
        : plan?.state !== "paid"
          ? ["upgrade to Pro"]
          : plan.tier === "FOUNDRY_TIER_PRO"
            ? ["upgrade to Max"]
            : []),
      // A plan that is sold lets its workspace bring a model key.
      ...(!isFoundryPro(workspaceId)
        ? []
        : owner
          ? ["add your own model key"]
          : reader === "WORKSPACE_ROLE_ADMIN"
            ? ["ask an owner to add a model key"]
            : ["add a model key"]),
    ].join(" or ");
  return reader === "WORKSPACE_ROLE_MEMBER"
    ? `${said} An owner can ${can}.`
    : `${said} To go on now, ${can}.`;
}

/**
 * Why AI work `req`'s caller asks of the workspace is refused before anything
 * is queued (the API's requireAllowance), or undefined where it may run.
 */
export function allowanceRefusal(
  workspaceId: string,
  { principal, grantee }: Pick<MockRequest, "principal" | "grantee">,
): MockReply | undefined {
  if (!aiUsedUp(workspaceId)) return undefined;
  const m = membership(workspaceId, principal.user.id),
    { resetsAt } = standing(workspaceId);
  return foundryPrecondition(
    workspaceId,
    FOUNDRY_AI_ALLOWANCE_USED,
    usedUpWords(
      workspaceId,
      grantee ? "restricted" : isReply(m) ? undefined : m.role,
    ),
    resetsAt ? { resets_at: resetsAt } : undefined,
  );
}
