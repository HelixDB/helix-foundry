import type { IncomingMessage, ServerResponse } from "node:http";
import foundrySwagger from "../../contract/foundry.swagger.json";
import planWork from "../../contract/plan-work.json";
import type {
  CreateFoundryProCheckoutRequest,
  CreateFoundryProCheckoutResponse,
  FoundryPaidTier,
  FoundryPlan,
  FoundryPlanChangeRequest,
  FoundryPlanEnded,
  FoundryPlanResponse,
  OpenBillingPortalRequest,
  OpenBillingPortalResponse,
} from "../../src/shared/wfe";
import { FOUNDRY_PLAN_ENDED, FOUNDRY_PRO_REQUIRED } from "../../src/shared/wfe";
import { allowanceRenewed } from "../allowance";
import { fail, id, ok, type MockReply, type MockRoute } from "../http";
import { escape, page, send } from "../pages";
import {
  LOCAL_TOKEN,
  config,
  db,
  isReply,
  membership,
  onReset,
} from "../state";
import { manages } from "./workspaces";

// Foundry Free, Pro and Max as the WFE serves them: the plan is read live, checkout returns a
// Stripe Checkout page (here the mock's own /mock/checkout) or charges a card
// on file, and cancel and resume act at the period end. Pro and Max are one
// Autumn group: checkout of the tier held attaches nothing, and checkout of
// the other one switches, to Max at once, charging the card on file, and to
// Pro at the period's end. The billing portal is /mock/billing-portal.
//
// This is the mock's one plan: every Pro gate reads isFoundryPro, which Max
// passes. Acme starts on Pro; a new workspace starts on Free. A local API
// passes every workspace.
//
// Trials are off, as on a stamp that gives none, until a test turns them on
// (POST /__mock/config):
// - `foundryTrialDays: n` gives a workspace on Free a trial of n days, from
//   its first plan read or first work (the backend's Plans.Begin), and
//   `foundryTrialRefused: "person" | "company"` none, as its owner, or
//   someone at their company, had one;
// - `foundryPlans: {"<workspaceId>": …}` puts a workspace in a state
//   (PlanKnob), once: paying takes it out of it;
// - `foundryPeriodEnded: true` brings a cancelled plan's period end: the
//   workspace is on the plan it switched to, else has ended where trials are
//   on, and is on Free where they aren't (`next`, which it says beforehand);
// - `foundryPastDue: true` leaves paid plans' last invoice unpaid.
// A workspace that ended is refused what contract/plan-work.json lists
// (`planned`, the backend's requirePlan), and its queued work waits
// (`stopped`).

type Paid = {
  state: "paid";
  tier: FoundryPaidTier;
  periodEnd: string;
  cancelAtPeriodEnd: boolean;
  // What it switches to at the period's end, as Autumn schedules a downgrade
  // (cancelAtPeriodEnd with it); resuming drops it.
  next?: FoundryPaidTier;
  // What the next read answers instead, as Autumn does for a moment after a
  // card on file was charged: the plan before.
  staleRead?: FoundryPlan;
};
// A trial of Pro, scheduled while its start is ahead; times in ms.
type Trial = { state: "trial"; startsAt: number; endsAt: number };
// It keeps its last plan, as the backend's Ended does.
type Ended = {
  state: "ended";
  tier: FoundryPaidTier;
  why: Required<Pick<FoundryPlanEnded, "at" | "why">> &
    Pick<FoundryPlanEnded, "companyDomain">;
};
type Plan = Paid | Trial | Ended;

/** A state a test puts a workspace in: a trial by its days, or ended, by why. */
export type PlanKnob =
  | { trial: { startsInDays?: number; endsInDays: number } }
  | { ended: "trial" | "paid" | "person" | "company" };

const plans = new Map<string, Plan>();
const knobs = config as typeof config & {
  foundryPeriodEnded?: boolean;
  foundryPastDue?: boolean;
  foundryTrialDays?: number;
  foundryTrialRefused?: "person" | "company";
  foundryPlans?: Record<string, PlanKnob>;
};
const DAY = 86_400_000;

const endedPlan = (
  workspaceId: string,
  why: Extract<PlanKnob, { ended: string }>["ended"],
  at = Date.now(),
  tier: FoundryPaidTier = "FOUNDRY_TIER_PRO",
): Ended => ({
  state: "ended",
  tier,
  why: {
    at: new Date(at).toISOString(),
    why: `FOUNDRY_PLAN_ENDED_WHY_${
      (
        {
          trial: "TRIAL_OVER",
          paid: "PAID_OVER",
          person: "PERSON_HAD_TRIAL",
          company: "COMPANY_HAD_TRIAL",
        } as const
      )[why]
    }`,
    ...(why === "company" && {
      // The owner's, as the backend names it.
      companyDomain: db.users
        .get(
          db.memberships.find(
            (m) =>
              m.workspaceId === workspaceId &&
              m.role === "WORKSPACE_ROLE_OWNER",
          )?.userId || "",
        )
        ?.email.split("@")[1],
    }),
  },
});

/**
 * Where the workspace stands now, undefined on Free: a trial past its end,
 * and a cancelled plan past its period where trials are on, have ended.
 */
export function heldPlan(workspaceId: string): Plan | undefined {
  const knob = knobs.foundryPlans?.[workspaceId];
  if (knob) {
    delete knobs.foundryPlans![workspaceId];
    const at = (days = 0) => Date.now() + days * DAY;
    plans.set(
      workspaceId,
      "ended" in knob
        ? endedPlan(workspaceId, knob.ended)
        : {
            state: "trial",
            startsAt: at(knob.trial.startsInDays),
            endsAt: at(knob.trial.endsInDays),
          },
    );
  }
  const p = plans.get(workspaceId);
  if (p?.state === "trial" && p.endsAt <= Date.now())
    plans.set(workspaceId, endedPlan(workspaceId, "trial", p.endsAt));
  if (p?.state === "paid" && p.cancelAtPeriodEnd && knobs.foundryPeriodEnded) {
    if (p.next) setFoundryPlan(workspaceId, p.next);
    else if (knobs.foundryTrialDays === undefined) plans.delete(workspaceId);
    else
      plans.set(
        workspaceId,
        endedPlan(workspaceId, "paid", Date.now(), p.tier),
      );
  }
  return plans.get(workspaceId);
}

/** `heldPlan`, giving a workspace on Free the trial, or the refusal, it starts with. */
function begin(workspaceId: string): Plan | undefined {
  const p = heldPlan(workspaceId);
  if (p || LOCAL_TOKEN !== null || knobs.foundryTrialDays === undefined)
    return p;
  plans.set(
    workspaceId,
    knobs.foundryTrialRefused
      ? endedPlan(workspaceId, knobs.foundryTrialRefused)
      : {
          state: "trial",
          startsAt: Date.now(),
          endsAt: Date.now() + knobs.foundryTrialDays * DAY,
        },
  );
  return heldPlan(workspaceId);
}

/** Why a question or a turn that waited as the plan ended never ran. */
export const PLAN_ENDED = "the workspace's Foundry plan ended before this ran";
/**
 * Whether the workspace's plan has ended, so its queued work waits, as the
 * backend's claims skip it (Workspaces.Stopped).
 */
export const stopped = (workspaceId: string) =>
  LOCAL_TOKEN === null && heldPlan(workspaceId)?.state === "ended";
// Checkout sessions waiting on the mock's checkout page, by session ID.
const sessions = new Map<
  string,
  { workspaceId: string; tier: FoundryPaidTier }
>();
// Client tokens already used per workspace: Autumn refuses a repeat (409).
const tokens = new Set<string>();
export const PROMO_CODE = "FOUNDRYTEST50";
const NAME: Record<FoundryPaidTier, string> = {
  FOUNDRY_TIER_PRO: "Foundry Pro",
  FOUNDRY_TIER_MAX: "Foundry Max",
};
const CODE: Record<FoundryPaidTier, string> = {
  FOUNDRY_TIER_PRO: "pro",
  FOUNDRY_TIER_MAX: "max",
};
const PAID = Object.keys(NAME) as FoundryPaidTier[];

onReset(() => {
  delete knobs.foundryPeriodEnded;
  delete knobs.foundryPastDue;
  delete knobs.foundryTrialDays;
  delete knobs.foundryTrialRefused;
  delete knobs.foundryPlans;
  plans.clear();
  sessions.clear();
  tokens.clear();
  setFoundryPlan("ws_acme", "FOUNDRY_TIER_PRO");
});

function view(p: Plan | undefined, read = false): FoundryPlan {
  if (!p) return { tier: "FOUNDRY_TIER_FREE" };
  if (p.state === "trial")
    return {
      tier: p.startsAt > Date.now() ? "FOUNDRY_TIER_FREE" : "FOUNDRY_TIER_PRO",
      trial: {
        startsAt: new Date(p.startsAt).toISOString(),
        endsAt: new Date(p.endsAt).toISOString(),
      },
    };
  if (p.state === "ended") return { tier: p.tier, ended: p.why };
  if (read && p.staleRead) {
    const stale = p.staleRead;
    p.staleRead = undefined;
    return stale;
  }
  return {
    tier: p.tier,
    pastDue: !!knobs.foundryPastDue,
    currentPeriodEnd: p.periodEnd,
    cancelAtPeriodEnd: p.cancelAtPeriodEnd,
    ...(p.next
      ? { nextPlanCode: CODE[p.next] }
      : knobs.foundryTrialDays === undefined && { nextPlanCode: "free" }),
  };
}

/**
 * True when the workspace has what Pro grants, as the WFE's Pro gate reads
 * it: Pro or Max, paid, tried or ended.
 */
export const isFoundryPro = (workspaceId: string) =>
  LOCAL_TOKEN !== null ||
  view(heldPlan(workspaceId)).tier !== "FOUNDRY_TIER_FREE";

/**
 * True when the workspace holds Foundry Max, the plan with log capture (CDC),
 * as the WFE's requireLogCapture reads the plan. A local install has every capture.
 */
export const isFoundryMax = (workspaceId: string) =>
  LOCAL_TOKEN !== null ||
  view(heldPlan(workspaceId)).tier === "FOUNDRY_TIER_MAX";

/** FailedPrecondition with the ErrorInfo the WFE's billingPrecondition adds. */
function billingPrecondition(
  workspaceId: string,
  reason: string,
  message: string,
): MockReply {
  const reply = fail("FAILED_PRECONDITION", message);
  return {
    ...reply,
    body: {
      ...(reply.body as object),
      details: [
        {
          "@type": "type.googleapis.com/google.rpc.ErrorInfo",
          reason,
          domain: "billing.helix-db.com",
          metadata: { workspace_id: workspaceId },
        },
      ],
    },
  };
}

/** The refusal of what a plan leaves out. */
export const proRequired = (workspaceId: string, message: string) =>
  billingPrecondition(workspaceId, FOUNDRY_PRO_REQUIRED, message);

// The routes that start work, by "METHOD path", through their operation ids.
const WORK = new Set(
  Object.entries(
    foundrySwagger.paths as Record<
      string,
      Record<string, { operationId?: string }>
    >,
  ).flatMap(([path, ops]) =>
    Object.entries(ops)
      .filter(([, op]) => planWork.includes(op.operationId || ""))
      .map(([method]) => `${method.toUpperCase()} ${path}`),
  ),
);

/**
 * `route`, refused as the backend's requirePlan refuses it (in its words) to
 * a member of a workspace whose plan has ended, when it starts work. A
 * workspace's first work starts its trial. An install refuses nothing.
 */
export function planned(route: MockRoute): MockRoute {
  if (
    LOCAL_TOKEN !== null ||
    route.public ||
    !WORK.has(`${route.method} ${route.path}`)
  )
    return route;
  return {
    ...route,
    handle: (req) => {
      const workspaceId = req.params.workspaceId!,
        m = membership(workspaceId, req.principal.user.id);
      const p = isReply(m) ? undefined : begin(workspaceId);
      if (p?.state !== "ended") return route.handle(req);
      const day = new Date(p.why.at!).toLocaleDateString("en-GB", {
          day: "numeric",
          month: "long",
          timeZone: "UTC",
        }),
        over =
          "Foundry has stopped working on new data. You can still read everything, and we keep your data for at least 60 days. An owner or admin can add a card to start it again.";
      return billingPrecondition(
        workspaceId,
        FOUNDRY_PLAN_ENDED,
        p.why.why === "FOUNDRY_PLAN_ENDED_WHY_PERSON_HAD_TRIAL"
          ? "The owner of this workspace has already had a free trial in another one. An owner or admin can add a card to use Foundry here."
          : p.why.why === "FOUNDRY_PLAN_ENDED_WHY_COMPANY_HAD_TRIAL"
            ? `Someone at ${p.why.companyDomain || "your company"} has already used the free trial. Ask them to invite you to their workspace, or add a card to use this one.`
            : p.why.why === "FOUNDRY_PLAN_ENDED_WHY_PAID_OVER"
              ? `Your Foundry plan ended on ${day}. ${over}`
              : `Your free trial of Foundry ended on ${day}. ${over}`,
      );
    },
  };
}

/**
 * Puts a workspace on Pro or Max, renewing in 30 days, or back on Free (as
 * when a cancelled plan reaches its period end).
 */
export function setFoundryPlan(
  workspaceId: string,
  tier: FoundryPaidTier | "FOUNDRY_TIER_FREE",
) {
  if (tier === "FOUNDRY_TIER_FREE") {
    plans.delete(workspaceId);
    return;
  }
  plans.set(workspaceId, {
    state: "paid",
    tier,
    periodEnd: new Date(Date.now() + 30 * DAY).toISOString(),
    cancelAtPeriodEnd: false,
  });
}

/** The caller's membership, refused unless they hold workspace.billing.manage. */
function billingManager(
  workspaceId: string | undefined,
  userId: string,
): string | MockReply {
  if (!workspaceId) return fail("INVALID_ARGUMENT", "workspace_id is required");
  const m = membership(workspaceId, userId);
  if (isReply(m)) return m;
  return manages(m)
    ? m.workspaceId
    : fail("PERMISSION_DENIED", "permission denied");
}

// Where Autumn sends the browser after checkout: the stamp's
// billing.autumn.foundry.return_url, https://<foundry-host>/settings/billing.
const returnUrl = () =>
  new URL(
    "/settings/billing",
    process.env.NEXT_PUBLIC_WORKOS_REDIRECT_URI || "http://localhost:3000",
  ).toString();

// Cancel and resume: whether the tier held ends with its period.
const endsWithPeriod =
  (cancel: boolean): MockRoute["handle"] =>
  ({ body, principal: { user } }) => {
    const req = (body || {}) as Partial<FoundryPlanChangeRequest>;
    const workspaceId = billingManager(req.workspaceId, user.id);
    if (typeof workspaceId !== "string") return workspaceId;
    const p = heldPlan(workspaceId);
    if (p?.state !== "paid")
      return fail(
        "FAILED_PRECONDITION",
        "the workspace is not on Foundry Pro or Max",
      );
    p.cancelAtPeriodEnd = cancel;
    delete p.next;
    return ok({ plan: view(p) } satisfies FoundryPlanResponse);
  };

export const billingRoutes: MockRoute[] = [
  {
    method: "GET",
    path: "/v1/foundry/plan",
    handle: ({ query, principal: { user } }) => {
      const workspaceId = query.get("workspaceId");
      if (!workspaceId)
        return fail("INVALID_ARGUMENT", "workspace_id is required");
      const m = membership(workspaceId, user.id);
      if (isReply(m)) return m;
      return ok({
        plan: view(begin(m.workspaceId), true),
      } satisfies FoundryPlanResponse);
    },
  },
  {
    method: "POST",
    path: "/v1/foundry/plan:checkout",
    handle: ({ body, principal: { user } }) => {
      const req = (body || {}) as Partial<CreateFoundryProCheckoutRequest>;
      const workspaceId = billingManager(req.workspaceId, user.id);
      if (typeof workspaceId !== "string") return workspaceId;
      if (!req.clientToken)
        return fail("INVALID_ARGUMENT", "client_token is required");
      // Unset is Pro (proto3 reads UNSPECIFIED, the zero value, as unset).
      const asked: string = req.tier || "FOUNDRY_TIER_UNSPECIFIED";
      const tier =
        asked === "FOUNDRY_TIER_UNSPECIFIED"
          ? "FOUNDRY_TIER_PRO"
          : PAID.find((t) => t === asked);
      if (!tier)
        return fail(
          "INVALID_ARGUMENT",
          "tier must be FOUNDRY_TIER_PRO or FOUNDRY_TIER_MAX",
        );
      const promo = (req.promoCode || "").trim();
      if (promo && promo !== PROMO_CODE)
        return fail(
          "INVALID_ARGUMENT",
          `the promotion code is invalid or does not apply to ${NAME[tier]}`,
        );
      const current = heldPlan(workspaceId);
      const paid = current?.state === "paid" && current;
      if (paid && paid.tier === tier) return ok({ plan: view(paid) });
      const key = `${workspaceId}:${req.clientToken}`;
      if (tokens.has(key))
        return fail(
          "UNAVAILABLE",
          "we could not confirm whether your payment went through; check the plan before trying again",
        );
      tokens.add(key);
      if (paid && tier === "FOUNDRY_TIER_PRO") {
        Object.assign(paid, { cancelAtPeriodEnd: true, next: tier });
        return ok({ plan: view(paid) });
      }
      if (paid || config.checkoutCardOnFile) {
        // Charged without a page (a switch always has a card on file); the
        // plan reads as it was for a moment.
        const before = view(current);
        setFoundryPlan(workspaceId, tier);
        allowanceRenewed();
        (plans.get(workspaceId) as Paid).staleRead = before;
        return ok({
          plan: before,
        } satisfies CreateFoundryProCheckoutResponse);
      }
      const session = id("cs");
      sessions.set(session, { workspaceId, tier });
      const url = new URL("/mock/checkout", process.env.MOCK_ORIGIN);
      url.searchParams.set("session", session);
      return ok({
        checkoutUrl: url.toString(),
        plan: view(current),
      } satisfies CreateFoundryProCheckoutResponse);
    },
  },
  {
    method: "POST",
    path: "/v1/foundry/plan:cancel",
    handle: endsWithPeriod(true),
  },
  {
    method: "POST",
    path: "/v1/foundry/plan:resume",
    handle: endsWithPeriod(false),
  },
  {
    method: "POST",
    path: "/v1/billing/portal",
    handle: ({ body, principal: { user } }) => {
      const req = (body || {}) as Partial<OpenBillingPortalRequest>;
      const workspaceId = billingManager(req.workspaceId, user.id);
      if (typeof workspaceId !== "string") return workspaceId;
      const url = new URL("/mock/billing-portal", process.env.MOCK_ORIGIN);
      url.searchParams.set("workspace", workspaceId);
      return ok({
        portalUrl: url.toString(),
      } satisfies OpenBillingPortalResponse);
    },
  },
];

/**
 * The hosted pages billing links open: Stripe Checkout (/mock/checkout) and
 * the billing portal (/mock/billing-portal). False if it is neither.
 */
export function handleBillingPage(
  req: IncomingMessage,
  res: ServerResponse,
  url: URL,
  raw: string,
): boolean {
  if (url.pathname === "/mock/billing-portal" && req.method === "GET") {
    const ws = db.workspaces.get(url.searchParams.get("workspace") || "");
    send(
      res,
      ws ? 200 : 404,
      page(
        "Mock billing portal",
        `<h1>Mock billing portal</h1><p>Invoices and payment methods for ${escape(ws?.displayName || "an unknown workspace")}.</p><a href="${escape(returnUrl())}">Return to Helix Foundry</a>`,
      ),
    );
    return true;
  }
  if (url.pathname !== "/mock/checkout") return false;
  if (req.method === "GET") {
    const session = url.searchParams.get("session") || "";
    const waiting = sessions.get(session);
    const ws = db.workspaces.get(waiting?.workspaceId || "");
    send(
      res,
      ws && waiting ? 200 : 404,
      ws && waiting
        ? page(
            "Mock checkout",
            `<h1>${NAME[waiting.tier]}</h1><p>Mock Stripe Checkout for ${escape(ws.displayName || ws.slug || ws.id)}. Nothing is charged.</p>
<form method="post" action="/mock/checkout"><input type="hidden" name="session" value="${escape(session)}"><button type="submit">Pay and subscribe</button></form>
<a href="${escape(returnUrl())}">Back to Helix Foundry</a>`,
          )
        : page("Mock checkout", "<h1>This checkout has expired</h1>"),
    );
    return true;
  }
  const session = new URLSearchParams(raw).get("session") || "";
  const waiting = sessions.get(session);
  if (!waiting) {
    send(res, 404, page("Mock checkout", "<h1>This checkout has expired</h1>"));
    return true;
  }
  sessions.delete(session);
  setFoundryPlan(waiting.workspaceId, waiting.tier);
  allowanceRenewed();
  res.writeHead(303, { Location: returnUrl() });
  res.end();
  return true;
}
