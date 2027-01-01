import {
  FOUNDRY_PRO_REQUIRED,
  type CreateFoundryProCheckoutRequest,
  type CreateFoundryProCheckoutResponse,
  type FoundryPaidTier,
  type FoundryPlan,
  type FoundryPlanResponse,
  type OpenBillingPortalResponse,
} from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { ApiError, api, refusedFor } from "../../api";

// Foundry's plans: a trial of Pro, then Pro or Max, and Free on a stamp that
// gives no trials.
// Autumn is the system of record and the WFE reads it live on every call, so
// the plan is cached for a minute here. Every plan offers the same connector
// kinds. Max grants everything Pro grants, so every Pro gate passes it.

/** Foundry's paid plans, in price order. */
export const PAID_TIERS = ["pro", "max"] as const;
export type PaidTier = (typeof PAID_TIERS)[number];
export type Tier = "free" | PaidTier;

/** What each plan is called after "Foundry". */
export const TIER_NAME: Record<Tier, string> = {
  free: "Free",
  pro: "Pro",
  max: "Max",
};

/**
 * The monthly prices. The WFE does not return them; these are the Autumn
 * plans foundry-pro's and foundry-max's.
 */
export const PLAN_PRICE: Record<Tier, string> = {
  free: "$0",
  pro: "$100",
  max: "$500",
};

/**
 * What each plan includes, as Settings › Plan and the site's agent pages
 * (src/server/agent-context.ts) list it. Every plan has every connector;
 * paid plans sync more often (the WFE's plan rules: Free daily, Pro hourly
 * reading only what changed, Max every 15 minutes).
 */
export const PLAN_FEATURES: Record<Tier, readonly string[]> = {
  free: [
    "Every connector, PostgreSQL, MySQL, S3 and API sources included",
    "Daily syncs and synced tables",
    "Ontology generation and versions",
  ],
  pro: ["Everything in Free", "Hourly syncs that read only what changed"],
  max: ["Everything in Free", "Syncs every 15 minutes"],
};

/**
 * How much AI work a paid plan holds beside the other, for someone choosing
 * between them during a trial or once it ended.
 */
export const PLAN_USAGE: Record<PaidTier, string> = {
  pro: "More usage",
  max: "Most usage",
};

const WFE_TIER: Record<PaidTier, FoundryPaidTier> = {
  pro: "FOUNDRY_TIER_PRO",
  max: "FOUNDRY_TIER_MAX",
};

/** Why a workspace's plan ended, or why it was given no trial. */
export type EndedWhy =
  | { kind: "trialOver" | "paidOver"; at: Date | null }
  | { kind: "personHadTrial" }
  | { kind: "companyHadTrial"; domain: string };

/** What a workspace's plan means for the page, one case per state. */
export type PlanSummary =
  | { state: "free" }
  // Free until a trial of Pro starts.
  | { state: "scheduled"; startsAt: Date; endsAt: Date }
  | { state: "trial"; endsAt: Date }
  | {
      // renewing: paid and renews at periodEnd. ending: cancelled, paid until
      // periodEnd. pastDue: an invoice is unpaid.
      state: "renewing" | "ending" | "pastDue";
      tier: PaidTier;
      periodEnd: Date | null;
      // What it goes on with unless it renews: a plan it is switching to, or
      // Free; null when Foundry stops working on new data.
      next: Tier | null;
    }
  // What it holds stays readable, and nothing new starts until it pays.
  | { state: "ended"; why: EndedWhy };
export type PaidSummary = Extract<PlanSummary, { tier: PaidTier }>;

const dateOf = (value?: string) => {
  const d = value ? new Date(value) : null;
  return d && !Number.isNaN(d.getTime()) ? d : null;
};

/**
 * Reads the WFE's plan. Anything but PRO or MAX is Free, as the backend
 * defines it. A trial that is running has its plan's tier, and one that is
 * scheduled the tier held until then, so this browser's clock never decides.
 *
 * @example
 * planSummary({ tier: "FOUNDRY_TIER_MAX", cancelAtPeriodEnd: true });
 * // { state: "ending", tier: "max", periodEnd: null, next: null }
 * planSummary({ ended: { why: "FOUNDRY_PLAN_ENDED_WHY_TRIAL_OVER" } });
 * // { state: "ended", why: { kind: "trialOver", at: null } }
 */
export function planSummary(plan: FoundryPlan | undefined): PlanSummary {
  if (plan?.ended) {
    const { why, at, companyDomain } = plan.ended;
    switch (why) {
      case "FOUNDRY_PLAN_ENDED_WHY_PAID_OVER":
        return { state: "ended", why: { kind: "paidOver", at: dateOf(at) } };
      case "FOUNDRY_PLAN_ENDED_WHY_PERSON_HAD_TRIAL":
        return { state: "ended", why: { kind: "personHadTrial" } };
      case "FOUNDRY_PLAN_ENDED_WHY_COMPANY_HAD_TRIAL":
        return {
          state: "ended",
          why: {
            kind: "companyHadTrial",
            domain: companyDomain || "your company",
          },
        };
      default:
        return { state: "ended", why: { kind: "trialOver", at: dateOf(at) } };
    }
  }
  const tier = PAID_TIERS.find((t) => WFE_TIER[t] === plan?.tier),
    startsAt = dateOf(plan?.trial?.startsAt),
    endsAt = dateOf(plan?.trial?.endsAt);
  if (startsAt && endsAt)
    return tier
      ? { state: "trial", endsAt }
      : { state: "scheduled", startsAt, endsAt };
  if (!tier || !plan) return { state: "free" };
  return {
    state: plan.pastDue
      ? "pastDue"
      : plan.cancelAtPeriodEnd
        ? "ending"
        : "renewing",
    tier,
    periodEnd: dateOf(plan.currentPeriodEnd),
    // A plan this page doesn't know stops nothing, as Free doesn't.
    next: plan.nextPlanCode
      ? (PAID_TIERS.find((t) => t === plan.nextPlanCode) ?? "free")
      : null,
  };
}

/**
 * How long a paid plan stays on once it is cancelled, and what follows it.
 *
 * @example
 * endingText({ state: "ending", tier: "pro", periodEnd, next: null });
 * // "Pro stays on until 31 January. After that Foundry stops working on new data. You can still read everything."
 */
export const endingText = ({ tier, periodEnd, next }: PaidSummary) =>
  `${TIER_NAME[tier]} stays on until ${planDay(periodEnd) || "the end of this period"}. ` +
  (next === null
    ? "After that Foundry stops working on new data. You can still read everything."
    : next === "free"
      ? "After that its faster syncs stop, and everything stays readable."
      : `After that it switches to ${TIER_NAME[next]}.`);

/** A day of the plan's as every page and the WFE's refusals write it, in UTC: "14 January". */
export const planDay = (d: Date | null) =>
  d
    ? d.toLocaleDateString("en-GB", {
        day: "numeric",
        month: "long",
        timeZone: "UTC",
      })
    : "";

/**
 * The days of a trial left, the one it ends on included; 0 once it is over.
 *
 * @example
 * daysLeft(new Date("2027-01-15T09:00:00Z"), Date.parse("2027-01-04T10:00:00Z")); // 11
 */
export const daysLeft = (endsAt: Date, now = Date.now()) =>
  Math.max(0, Math.ceil((endsAt.getTime() - now) / 86_400_000));

/**
 * The plan in a line, and what to do about it where something should be: a
 * trial's days, the day Foundry stops for its last three (a trial's or a
 * cancelled plan's), an unpaid invoice it will stop over, or that it has
 * stopped. Null while there is nothing to say, as where Free follows.
 *
 * @example
 * planLine({ state: "trial", endsAt }, now); // { text: "11 days of Pro left" }
 * planLine({ state: "trial", endsAt }, now); // { text: "Pro ends Thursday", action: "Add a card" }
 * planLine({ state: "free" }); // null
 */
export function planLine(
  plan: PlanSummary,
  now = Date.now(),
): { text: string; action?: string } | null {
  const ends = (name: string, at: Date) => {
    const today = planDay(new Date(now)) === planDay(at);
    return `${name} ends ${today || !daysLeft(at, now) ? "today" : at.toLocaleDateString("en-US", { weekday: "long", timeZone: "UTC" })}`;
  };
  switch (plan.state) {
    case "trial": {
      const days = daysLeft(plan.endsAt, now);
      return days > 3
        ? { text: `${days} days of Pro left` }
        : { text: ends("Pro", plan.endsAt), action: "Add a card" };
    }
    case "ending": {
      const { tier, periodEnd, next } = plan,
        name = TIER_NAME[tier];
      return next === null && periodEnd && daysLeft(periodEnd, now) <= 3
        ? { text: ends(name, periodEnd), action: `Resume ${name}` }
        : null;
    }
    case "pastDue":
      return plan.next === null
        ? { text: "Payment due", action: "Update card" }
        : null;
    case "ended":
      return {
        text:
          plan.why.kind === "trialOver" || plan.why.kind === "paidOver"
            ? "Foundry has stopped"
            : "No Foundry plan yet",
        action: "Add a card",
      };
    default:
      return null;
  }
}

/**
 * What a workspace whose plan has ended says, to `reader`: owners and admins
 * may add a card, so a button beside it says so; anyone else is told who can.
 *
 * @example
 * endedNotice({ kind: "trialOver", at: null }, { role: "owner", name: "Acme" }).title;
 * // "Foundry has stopped working on new data"
 */
export function endedNotice(
  why: EndedWhy,
  { role, name }: { role: "owner" | "admin" | "member"; name: string },
): { title: string; text: string } {
  const member = role === "member",
    ask = `Ask an owner or admin of ${name} to add a card`;
  switch (why.kind) {
    case "personHadTrial":
      return {
        // The owner it names may not be the one reading: a workspace may
        // have several.
        title:
          "The owner of this workspace has already had a free trial in another one",
        text: `${member ? ask : "Add a card"} to use Foundry here.`,
      };
    case "companyHadTrial":
      return {
        title: `Someone at ${why.domain} has already used the free trial`,
        text: member
          ? `Ask them to invite you to their workspace, or ask an owner or admin of ${name} to add a card.`
          : "Ask them to invite you to their workspace, or add a card to use this one.",
      };
    default:
      return {
        title: "Foundry has stopped working on new data",
        text: [
          why.at &&
            `Your ${why.kind === "trialOver" ? "free trial" : "Foundry plan"} ended on ${planDay(why.at)}.`,
          "You can still read everything. We keep your data for at least 60 days.",
          member && `${ask}.`,
        ]
          .filter(Boolean)
          .join(" "),
      };
  }
}

export const planKey = (workspaceId: string) => [workspaceId, "foundry-plan"];
export const planQuery = (workspaceId: string) => ({
  queryKey: planKey(workspaceId),
  queryFn: async () =>
    (
      await api<FoundryPlanResponse>(
        "/v1/foundry/plan?workspaceId=" + encodeURIComponent(workspaceId),
      )
    ).plan || {},
  staleTime: 60_000,
});

/**
 * True when the WFE refused an action because the workspace is on Free
 * (google.rpc.ErrorInfo reason FOUNDRY_PRO_REQUIRED). Show <ProGate/> then.
 */
export const isProRequired = (error: unknown): boolean =>
  refusedFor(error, FOUNDRY_PRO_REQUIRED);

/**
 * What a failed checkout means. "refused": the BFF or the WFE said no (a 4xx:
 * a bad promotion code, a declined card, no permission, CSRF) and nothing was
 * charged, so the next click is a new purchase. "unsure": no answer, or a 5xx
 * such as UNAVAILABLE for a token Autumn already saw; the charge may have gone
 * through, so read the plan before offering checkout again. Autumn refuses a
 * second attach of a held plan, so a new purchase never charges twice.
 *
 * @example
 * checkoutFailure(new ApiError("bad code", 400, 3)); // "refused"
 * checkoutFailure(new TypeError("fetch failed")); // "unsure"
 */
export function checkoutFailure(error: unknown): "refused" | "unsure" {
  return error instanceof ApiError && error.status >= 400 && error.status < 500
    ? "refused"
    : "unsure";
}

/**
 * A billing page the WFE sent the browser to (Stripe Checkout, the billing
 * portal), refused unless it is https, or http on a loopback host (the mock).
 * The browser navigates there, so nothing else (javascript:, data:) passes.
 *
 * @example
 * billingPage("https://checkout.stripe.com/c/pay/cs_1"); // the same URL
 * billingPage("javascript:alert(1)"); // throws
 */
export function billingPage(raw: string): string {
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    throw new Error("The billing page’s address is not valid.");
  }
  const loopback = ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname);
  if (url.protocol === "https:" || (url.protocol === "http:" && loopback))
    return url.toString();
  throw new Error("The billing page’s address is not valid.");
}

export type CheckoutResult =
  // Finish paying on Stripe Checkout, which returns to /settings/billing.
  | { kind: "redirect"; url: string }
  // A card on file was charged; the plan may read Free for a moment.
  | { kind: "charged"; plan: FoundryPlan };

/**
 * Buys `tier`, or switches to it from the other paid plan (one Autumn group,
 * so the new plan replaces the old). Asking for the plan already held
 * attaches nothing and answers it as "charged".
 */
export async function startCheckout({
  tier,
  ...req
}: Omit<CreateFoundryProCheckoutRequest, "tier"> & {
  tier: PaidTier;
}): Promise<CheckoutResult> {
  const promoCode = req.promoCode?.trim();
  const res = await api<CreateFoundryProCheckoutResponse>(
    "/v1/foundry/plan:checkout",
    { ...req, promoCode: promoCode || undefined, tier: WFE_TIER[tier] },
  );
  return res.checkoutUrl
    ? { kind: "redirect", url: billingPage(res.checkoutUrl) }
    : { kind: "charged", plan: res.plan || {} };
}

/** Cancels or resumes whichever paid plan the workspace holds. */
export const cancelPlan = async (workspaceId: string) => {
  const { plan } = await api<FoundryPlanResponse>("/v1/foundry/plan:cancel", {
    workspaceId,
  });
  trackEvent("plan_cancelled");
  return plan || {};
};
export const resumePlan = async (workspaceId: string) => {
  const { plan } = await api<FoundryPlanResponse>("/v1/foundry/plan:resume", {
    workspaceId,
  });
  trackEvent("plan_resumed");
  return plan || {};
};

/** The hosted billing portal's URL (invoices, payment methods). */
export async function billingPortalUrl(workspaceId: string) {
  const { portalUrl } = await api<OpenBillingPortalResponse>(
    "/v1/billing/portal",
    { workspaceId },
  );
  if (!portalUrl) throw new Error("Couldn’t open the billing portal.");
  return billingPage(portalUrl);
}

// A checkout that left for Stripe (or charged a card) is remembered for this
// tab, with the plan it bought, so /settings/billing keeps reading the plan
// until that plan shows up.
const CHECKOUT_KEY = "foundry.checkout";
// How long after a checkout the billing page keeps checking.
export const CONFIRM_WINDOW_MS = 10 * 60_000;

export function rememberCheckout(
  workspaceId: string,
  tier: PaidTier,
  now = Date.now(),
) {
  try {
    sessionStorage.setItem(
      CHECKOUT_KEY,
      JSON.stringify({ workspaceId, tier, now }),
    );
  } catch {
    // Storage blocked: the page just shows the plan as the WFE reads it.
  }
}
/**
 * The plan this tab recently started a checkout of for `workspaceId`, or null.
 *
 * @example
 * rememberCheckout("ws_1", "max", 0);
 * pendingCheckout("ws_1", 1000); // "max"
 * pendingCheckout("ws_2", 1000); // null
 */
export function pendingCheckout(
  workspaceId: string,
  now = Date.now(),
): PaidTier | null {
  try {
    const raw = JSON.parse(sessionStorage.getItem(CHECKOUT_KEY) || "null") as {
      workspaceId?: unknown;
      tier?: unknown;
      now?: unknown;
    } | null;
    const tier = PAID_TIERS.find((t) => t === raw?.tier);
    return tier &&
      raw?.workspaceId === workspaceId &&
      typeof raw.now === "number" &&
      now - raw.now < CONFIRM_WINDOW_MS
      ? tier
      : null;
  } catch {
    return null;
  }
}
export function forgetCheckout() {
  try {
    sessionStorage.removeItem(CHECKOUT_KEY);
  } catch {
    // Nothing to forget.
  }
}
