import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  ApiError,
  api,
  clearCsrfToken,
  errorText,
  onRefused,
  refusedFor,
} from "@/web/api";
import { canManage } from "@/web/ui";
import {
  CONFIRM_WINDOW_MS,
  PAID_TIERS,
  PLAN_PRICE,
  TIER_NAME,
  billingPage,
  billingPortalUrl,
  cancelPlan,
  checkoutFailure,
  daysLeft,
  endedNotice,
  endingText,
  forgetCheckout,
  isProRequired,
  pendingCheckout,
  planLine,
  planQuery,
  planSummary,
  rememberCheckout,
  resumePlan,
  startCheckout,
} from "@/web/areas/workspace/plan";
import {
  FOUNDRY_AI_ALLOWANCE_USED,
  FOUNDRY_PLAN_ENDED,
  type FoundryPlanEndedWhy,
  type FoundryTier,
} from "@/shared/wfe";

// The workspace area's plan logic: reading the WFE's FoundryPlan (Free, Pro
// or Max), the Pro gate's error check, one purchase per client token, and the
// checkout calls.

describe("plans", () => {
  it("sells Pro at $100 and Max at $500 a month, in that order", () => {
    expect(PAID_TIERS).toEqual(["pro", "max"]);
    expect(PLAN_PRICE).toEqual({ free: "$0", pro: "$100", max: "$500" });
    expect(TIER_NAME).toEqual({ free: "Free", pro: "Pro", max: "Max" });
  });
});

describe("planSummary", () => {
  it("is Free unless the WFE says PRO or MAX", () => {
    expect(planSummary(undefined)).toEqual({ state: "free" });
    expect(planSummary({})).toEqual({ state: "free" });
    expect(planSummary({ tier: "FOUNDRY_TIER_FREE" })).toEqual({
      state: "free",
    });
    expect(planSummary({ tier: "FOUNDRY_TIER_UNSPECIFIED" })).toEqual({
      state: "free",
    });
    // Paid-only fields on a Free plan mean nothing.
    expect(planSummary({ tier: "FOUNDRY_TIER_FREE", pastDue: true })).toEqual({
      state: "free",
    });
    // A tier this page doesn't know yet, or a prototype key, is not paid.
    for (const tier of ["FOUNDRY_TIER_BUSINESS", "constructor", "pro"])
      expect(planSummary({ tier: tier as FoundryTier })).toEqual({
        state: "free",
      });
  });

  it("reads Max as Pro is read", () => {
    const end = "2026-11-17T09:00:00Z";
    expect(
      planSummary({ tier: "FOUNDRY_TIER_MAX", currentPeriodEnd: end }),
    ).toEqual({
      tier: "max",
      state: "renewing",
      periodEnd: new Date(end),
      next: null,
    });
    expect(
      planSummary({ tier: "FOUNDRY_TIER_MAX", cancelAtPeriodEnd: true }),
    ).toEqual({ tier: "max", state: "ending", periodEnd: null, next: null });
    expect(
      planSummary({
        tier: "FOUNDRY_TIER_MAX",
        pastDue: true,
        cancelAtPeriodEnd: true,
      }),
    ).toEqual({ tier: "max", state: "pastDue", periodEnd: null, next: null });
  });

  it("reads Pro's state, past due first", () => {
    const end = "2026-11-17T09:00:00Z";
    expect(
      planSummary({ tier: "FOUNDRY_TIER_PRO", currentPeriodEnd: end }),
    ).toEqual({
      tier: "pro",
      state: "renewing",
      periodEnd: new Date(end),
      next: null,
    });
    expect(
      planSummary({
        tier: "FOUNDRY_TIER_PRO",
        cancelAtPeriodEnd: true,
        currentPeriodEnd: end,
      }),
    ).toEqual({
      tier: "pro",
      state: "ending",
      periodEnd: new Date(end),
      next: null,
    });
    expect(
      planSummary({
        tier: "FOUNDRY_TIER_PRO",
        pastDue: true,
        cancelAtPeriodEnd: true,
      }),
    ).toEqual({ tier: "pro", state: "pastDue", periodEnd: null, next: null });
  });

  it("drops a period end it cannot read", () => {
    expect(
      planSummary({ tier: "FOUNDRY_TIER_PRO", currentPeriodEnd: "soon" }),
    ).toEqual({ tier: "pro", state: "renewing", periodEnd: null, next: null });
  });

  it("reads what follows a paid plan: a switch, Free, or nothing", () => {
    const next = (nextPlanCode?: string) => {
      const s = planSummary({ tier: "FOUNDRY_TIER_MAX", nextPlanCode });
      return "tier" in s && s.next;
    };
    expect(next("pro")).toBe("pro");
    expect(next("free")).toBe("free");
    expect(next("starter")).toBe("free");
    expect(next("")).toBeNull();
    expect(next()).toBeNull();
  });
});

describe("endingText", () => {
  it("says what happens after the period, never that work goes on when it stops", () => {
    const ending = { state: "ending", tier: "max" } as const,
      periodEnd = new Date(2020, 0, 31, 12);
    expect(endingText({ ...ending, periodEnd, next: null })).toBe(
      "Max stays on until Jan 31, 2020. After that Foundry stops working on new data. You can still read everything.",
    );
    expect(endingText({ ...ending, periodEnd: null, next: "free" })).toBe(
      "Max stays on until the end of this period. After that its faster syncs stop, and everything stays readable.",
    );
    expect(endingText({ ...ending, periodEnd, next: "pro" })).toBe(
      "Max stays on until Jan 31, 2020. After that it switches to Pro.",
    );
  });
});

describe("a trial and its end", () => {
  const startsAt = "2027-01-15T09:00:00Z",
    endsAt = "2027-01-29T09:00:00Z";

  it("reads a trial by the tier it gives, whatever this browser's clock says", () => {
    expect(
      planSummary({ tier: "FOUNDRY_TIER_PRO", trial: { startsAt, endsAt } }),
    ).toEqual({ state: "trial", endsAt: new Date(endsAt) });
    expect(
      planSummary({ tier: "FOUNDRY_TIER_FREE", trial: { startsAt, endsAt } }),
    ).toEqual({
      state: "scheduled",
      startsAt: new Date(startsAt),
      endsAt: new Date(endsAt),
    });
  });

  it("reads a trial without its times as the plan beside it", () => {
    expect(planSummary({ tier: "FOUNDRY_TIER_PRO", trial: {} })).toEqual({
      state: "renewing",
      tier: "pro",
      periodEnd: null,
      next: null,
    });
    expect(
      planSummary({ tier: "FOUNDRY_TIER_FREE", trial: { startsAt } }),
    ).toEqual({ state: "free" });
  });

  it("reads why a plan ended, whatever plan it was", () => {
    const ended = (why?: FoundryPlanEndedWhy, more = {}) =>
      planSummary({
        tier: "FOUNDRY_TIER_MAX",
        ended: { at: endsAt, why, ...more },
      });
    expect(ended("FOUNDRY_PLAN_ENDED_WHY_TRIAL_OVER")).toEqual({
      state: "ended",
      why: { kind: "trialOver", at: new Date(endsAt) },
    });
    expect(ended("FOUNDRY_PLAN_ENDED_WHY_PAID_OVER")).toEqual({
      state: "ended",
      why: { kind: "paidOver", at: new Date(endsAt) },
    });
    expect(ended("FOUNDRY_PLAN_ENDED_WHY_PERSON_HAD_TRIAL")).toEqual({
      state: "ended",
      why: { kind: "personHadTrial" },
    });
    expect(
      ended("FOUNDRY_PLAN_ENDED_WHY_COMPANY_HAD_TRIAL", {
        companyDomain: "acme.com",
      }),
    ).toEqual({
      state: "ended",
      why: { kind: "companyHadTrial", domain: "acme.com" },
    });
    // A reason this page doesn't know, or none, is still an end.
    for (const why of [
      undefined,
      "FOUNDRY_PLAN_ENDED_WHY_UNSPECIFIED",
      "FOUNDRY_PLAN_ENDED_WHY_LATER" as FoundryPlanEndedWhy,
    ] as const)
      expect(ended(why)).toEqual({
        state: "ended",
        why: { kind: "trialOver", at: new Date(endsAt) },
      });
    expect(planSummary({ ended: {} })).toEqual({
      state: "ended",
      why: { kind: "trialOver", at: null },
    });
  });

  it("counts the day a trial ends on, and never below none", () => {
    const end = new Date(endsAt),
      at = (iso: string) => daysLeft(end, Date.parse(iso));
    expect(at(startsAt)).toBe(14);
    expect(at("2027-01-15T09:00:01Z")).toBe(14);
    expect(at("2027-01-18T10:00:00Z")).toBe(11);
    expect(at("2027-01-29T08:59:59Z")).toBe(1);
    expect(at(endsAt)).toBe(0);
    expect(at("2027-02-03T00:00:00Z")).toBe(0);
  });

  it("names the day for a trial's last three", () => {
    // Noon here, so no zone the tests run in moves the weekday.
    const end = new Date(2027, 0, 28, 12),
      at = (day: number, hour = 12) => new Date(2027, 0, day, hour).getTime(),
      left = (day: number, hour?: number) =>
        planLine({ state: "trial", endsAt: end }, at(day, hour)),
      action = "Add a card";
    expect(left(14)).toEqual({ text: "14 days of Pro left" });
    expect(left(24)).toEqual({ text: "4 days of Pro left" });
    expect(left(24, 13)).toEqual({ text: "4 days of Pro left" });
    expect(left(25)).toEqual({ text: "Pro ends Thursday", action });
    expect(left(27)).toEqual({ text: "Pro ends Thursday", action });
    expect(left(28, 1)).toEqual({ text: "Pro ends today", action });
    // Past its end until the plan is read again.
    expect(left(29)).toEqual({ text: "Pro ends today", action });
  });

  it("warns of a cancelled or unpaid plan only where Foundry would stop", () => {
    const periodEnd = new Date(2027, 0, 28, 12),
      line = (
        state: "renewing" | "ending" | "pastDue",
        next: "free" | "pro" | null,
        day: number,
        end: Date | null = periodEnd,
      ) =>
        planLine(
          { state, tier: "max", periodEnd: end, next },
          new Date(2027, 0, day, 12).getTime(),
        );
    expect(line("ending", null, 24)).toBeNull();
    expect(line("ending", null, 25)).toEqual({
      text: "Max ends Thursday",
      action: "Resume Max",
    });
    expect(line("ending", null, 28)?.text).toBe("Max ends today");
    expect(line("ending", null, 25, null)).toBeNull();
    expect(line("pastDue", null, 2)).toEqual({
      text: "Payment due",
      action: "Update card",
    });
    // Free, or a plan it switches to, goes on working.
    for (const next of ["free", "pro"] as const) {
      expect(line("ending", next, 27)).toBeNull();
      expect(line("pastDue", next, 27)).toBeNull();
    }
    expect(line("renewing", null, 28)).toBeNull();
    expect(planLine({ state: "free" })).toBeNull();
  });

  it("says what stopped, what stays and who can start it again", () => {
    const owner = { role: "owner", name: "Acme" } as const,
      admin = { role: "admin", name: "Acme" } as const,
      member = { role: "member", name: "Acme" } as const;
    const stays =
      "You can still read everything. We keep your data for at least 60 days.";
    const at = new Date(2020, 2, 3, 12);
    expect(endedNotice({ kind: "trialOver", at }, owner)).toEqual({
      title: "Foundry has stopped working on new data",
      text: `Your free trial ended on Mar 3, 2020. ${stays}`,
    });
    expect(endedNotice({ kind: "trialOver", at: null }, member).text).toBe(
      `${stays} Ask an owner or admin of Acme to add a card.`,
    );
    expect(endedNotice({ kind: "paidOver", at }, admin)).toEqual({
      title: "Foundry has stopped working on new data",
      text: `Your Foundry plan ended on Mar 3, 2020. ${stays}`,
    });
    expect(endedNotice({ kind: "paidOver", at: null }, owner).text).toBe(stays);
    // The same for every reader: a second owner never had it.
    for (const reader of [owner, admin])
      expect(endedNotice({ kind: "personHadTrial" }, reader)).toEqual({
        title:
          "The owner of this workspace has already had a free trial in another one",
        text: "Add a card to use Foundry here.",
      });
    expect(endedNotice({ kind: "personHadTrial" }, member).text).toBe(
      "Ask an owner or admin of Acme to add a card to use Foundry here.",
    );
    const company = { kind: "companyHadTrial", domain: "acme.com" } as const;
    expect(endedNotice(company, owner)).toEqual({
      title: "Someone at acme.com has already used the free trial",
      text: "Ask them to invite you to their workspace, or add a card to use this one.",
    });
    expect(endedNotice(company, member).text).toBe(
      "Ask them to invite you to their workspace, or ask an owner or admin of Acme to add a card.",
    );
  });
});

describe("work refused because the plan has ended", () => {
  const refusal = {
    code: 9,
    message:
      "Your free trial of Foundry ended on 29 January. Foundry has stopped working on new data. An owner or admin can add a card to start it again.",
    details: [{ reason: "FOUNDRY_PLAN_ENDED" }],
  };
  afterEach(() => vi.unstubAllGlobals());

  it("tells the shell, and says only why where it was asked for", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => Response.json(refusal, { status: 400 })),
    );
    const heard: string[] = [],
      stop = onRefused(FOUNDRY_PLAN_ENDED, (message) => heard.push(message));
    const error = await api("/v1/x").catch((e) => e);
    expect(refusedFor(error, "FOUNDRY_PLAN_ENDED")).toBe(true);
    expect(errorText(error)).toBe(
      "Your free trial of Foundry ended on 29 January.",
    );
    // A refusal of one sentence keeps its one full stop.
    expect(
      errorText(new ApiError("the plan has ended.", 400, 9, refusal.details)),
    ).toBe("the plan has ended.");
    expect(heard).toEqual([refusal.message]);
    stop();
    await api("/v1/x").catch(() => {});
    expect(heard).toHaveLength(1);
  });

  it("tells who listens for a workspace's AI being used up which route said so, and no one else", async () => {
    const message =
      "This workspace has used its AI for this period. Ask an owner.";
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        Response.json(
          {
            ...refusal,
            message,
            details: [{ reason: FOUNDRY_AI_ALLOWANCE_USED }],
          },
          { status: 400 },
        ),
      ),
    );
    const heard = vi.fn(),
      ended = vi.fn(),
      stops = [
        onRefused(FOUNDRY_AI_ALLOWANCE_USED, heard),
        onRefused(FOUNDRY_PLAN_ENDED, ended),
      ];
    const error = await api("/v1/workspaces/w/foundry/agent/turns").catch(
      (e) => e,
    );
    expect(heard.mock.calls).toEqual([
      [message, "/v1/workspaces/w/foundry/agent/turns"],
    ]);
    expect(ended).not.toHaveBeenCalled();
    // Its words say what to do next, so the page shows all of them.
    expect(errorText(error)).toBe(message);
    stops.forEach((stop) => stop());
  });

  it("hears nothing of any other refusal", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        Response.json(
          { ...refusal, details: [{ reason: "FOUNDRY_PRO_REQUIRED" }, null] },
          { status: 400 },
        ),
      ),
    );
    const heard = vi.fn(),
      stop = onRefused(FOUNDRY_PLAN_ENDED, heard);
    const error = await api("/v1/x").catch((e) => e);
    expect(heard).not.toHaveBeenCalled();
    expect(errorText(error)).toBe(refusal.message);
    expect(refusedFor(new TypeError("no"), "FOUNDRY_PLAN_ENDED")).toBe(false);
    stop();
  });
});

describe("canManage", () => {
  it("is owners and admins", () => {
    expect(canManage("owner")).toBe(true);
    expect(canManage("admin")).toBe(true);
    expect(canManage("member")).toBe(false);
  });
});

describe("isProRequired", () => {
  const info = (reason: string) => ({
    "@type": "type.googleapis.com/google.rpc.ErrorInfo",
    reason,
    domain: "billing.helix-db.com",
  });

  it("finds FOUNDRY_PRO_REQUIRED in the WFE's details", () => {
    expect(
      isProRequired(
        new ApiError("People enrichment needs Foundry Pro", 400, 9, [
          info("FOUNDRY_PRO_REQUIRED"),
        ]),
      ),
    ).toBe(true);
  });

  it("is false for anything else", () => {
    expect(isProRequired(new ApiError("no", 400, 9))).toBe(false);
    expect(
      isProRequired(new ApiError("no", 400, 9, [info("WORKSPACE_SUSPENDED")])),
    ).toBe(false);
    expect(isProRequired(new ApiError("no", 400, 9, [null, "x", 3]))).toBe(
      false,
    );
    expect(isProRequired(new Error("FOUNDRY_PRO_REQUIRED"))).toBe(false);
    expect(isProRequired({ details: [info("FOUNDRY_PRO_REQUIRED")] })).toBe(
      false,
    );
  });
});

describe("checkoutFailure", () => {
  it("is refused when the BFF or the WFE said no", () => {
    // INVALID_ARGUMENT: a refused promotion code.
    expect(checkoutFailure(new ApiError("code", 400, 3))).toBe("refused");
    // FAILED_PRECONDITION: a declined card.
    expect(checkoutFailure(new ApiError("declined", 400, 9))).toBe("refused");
    expect(checkoutFailure(new ApiError("denied", 403, 7))).toBe("refused");
    expect(checkoutFailure(new ApiError("csrf", 403, "CSRF_REJECTED"))).toBe(
      "refused",
    );
  });

  it("is unsure when the charge may have gone through", () => {
    // UNAVAILABLE: Autumn saw the token already, or did not answer.
    expect(checkoutFailure(new ApiError("unsure", 503, 14))).toBe("unsure");
    expect(checkoutFailure(new ApiError("internal", 500, 13))).toBe("unsure");
    // A lost connection is not an ApiError at all.
    expect(checkoutFailure(new TypeError("fetch failed"))).toBe("unsure");
    expect(checkoutFailure(undefined)).toBe("unsure");
  });
});

describe("billingPage", () => {
  it("follows https, and http only on loopback", () => {
    expect(billingPage("https://checkout.stripe.com/c/pay/cs_1#x")).toBe(
      "https://checkout.stripe.com/c/pay/cs_1#x",
    );
    expect(billingPage("http://127.0.0.1:4010/mock/checkout?s=1")).toBe(
      "http://127.0.0.1:4010/mock/checkout?s=1",
    );
    expect(billingPage("http://localhost:3000/settings/billing")).toBe(
      "http://localhost:3000/settings/billing",
    );
  });

  it.each([
    "javascript:alert(1)",
    "data:text/html,hi",
    "http://checkout.stripe.com/c",
    "//evil.example/x",
    "/settings/billing",
    "",
  ])("refuses %j", (raw) => {
    expect(() => billingPage(raw)).toThrow("not valid");
  });
});

describe("checkout memory", () => {
  let store: Map<string, string>;
  beforeEach(() => {
    store = new Map();
    vi.stubGlobal("sessionStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
      removeItem: (k: string) => void store.delete(k),
    });
  });
  afterEach(() => vi.unstubAllGlobals());

  it("remembers a checkout's plan for its workspace, for a while", () => {
    rememberCheckout("ws_1", "pro", 1000);
    expect(pendingCheckout("ws_1", 1000)).toBe("pro");
    expect(pendingCheckout("ws_2", 1000)).toBeNull();
    expect(pendingCheckout("ws_1", 1000 + CONFIRM_WINDOW_MS - 1)).toBe("pro");
    expect(pendingCheckout("ws_1", 1000 + CONFIRM_WINDOW_MS)).toBeNull();
    // The latest checkout wins.
    rememberCheckout("ws_1", "max", 2000);
    expect(pendingCheckout("ws_1", 2000)).toBe("max");
    forgetCheckout();
    expect(pendingCheckout("ws_1", 2000)).toBeNull();
  });

  it("ignores what it did not write", () => {
    store.set("foundry.checkout", "{not json");
    expect(pendingCheckout("ws_1")).toBeNull();
    store.set("foundry.checkout", JSON.stringify({ workspaceId: "ws_1" }));
    expect(pendingCheckout("ws_1")).toBeNull();
    // Without a plan it bought, or with one this page doesn't sell.
    for (const tier of [undefined, "free", "FOUNDRY_TIER_MAX", "constructor"]) {
      store.set(
        "foundry.checkout",
        JSON.stringify({ workspaceId: "ws_1", tier, now: Date.now() }),
      );
      expect(pendingCheckout("ws_1"), String(tier)).toBeNull();
    }
  });

  it("works without storage", () => {
    vi.stubGlobal("sessionStorage", {
      getItem: () => {
        throw new Error("blocked");
      },
      setItem: () => {
        throw new Error("blocked");
      },
      removeItem: () => {
        throw new Error("blocked");
      },
    });
    expect(() => rememberCheckout("ws_1", "max")).not.toThrow();
    expect(pendingCheckout("ws_1")).toBeNull();
    expect(() => forgetCheckout()).not.toThrow();
  });
});

describe("plan calls", () => {
  type Call = { url: string; init: RequestInit };
  let calls: Call[], replies: Response[];
  const json = (status: number, body: unknown) =>
    new Response(JSON.stringify(body), {
      status,
      headers: { "content-type": "application/json" },
    });
  beforeEach(() => {
    calls = [];
    // Each test starts without a CSRF token, so its first unsafe call asks.
    clearCsrfToken();
    replies = [json(200, { token: "csrf", expiresInSeconds: 3600 })];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init: RequestInit = {}) => {
        calls.push({ url, init });
        return replies.shift() ?? json(500, { message: "no reply queued" });
      }),
    );
    vi.stubGlobal("window", {
      location: { pathname: "/", search: "", hash: "", assign: () => {} },
    });
  });
  afterEach(() => vi.unstubAllGlobals());
  const sent = (i: number) => JSON.parse(String(calls[i]!.init.body));
  const posts = () => calls.filter((c) => c.url !== "/papi/csrf");

  it("reads the plan for the workspace", async () => {
    replies = [json(200, { plan: { tier: "FOUNDRY_TIER_PRO" } })];
    const q = planQuery("ws 1");
    expect(q.queryKey).toEqual(["ws 1", "foundry-plan"]);
    expect(await q.queryFn()).toEqual({ tier: "FOUNDRY_TIER_PRO" });
    expect(calls[0]!.url).toBe("/papi/v1/foundry/plan?workspaceId=ws%201");
    replies = [json(200, {})];
    expect(await q.queryFn()).toEqual({});
  });

  it("redirects to Stripe Checkout, or reports a charged card", async () => {
    replies.push(
      json(200, {
        checkoutUrl: "https://checkout.stripe.test/c",
        plan: { tier: "FOUNDRY_TIER_FREE" },
      }),
      json(200, { plan: { tier: "FOUNDRY_TIER_FREE" } }),
      json(200, {}),
    );
    expect(
      await startCheckout({
        workspaceId: "ws_1",
        clientToken: "t1",
        promoCode: "  FOUNDRYTEST50 ",
        tier: "pro",
      }),
    ).toEqual({ kind: "redirect", url: "https://checkout.stripe.test/c" });
    expect(posts()[0]!.url).toBe("/papi/v1/foundry/plan:checkout");
    // The tier is always sent, Pro included.
    expect(sent(1)).toEqual({
      workspaceId: "ws_1",
      clientToken: "t1",
      promoCode: "FOUNDRYTEST50",
      tier: "FOUNDRY_TIER_PRO",
    });
    expect(
      await startCheckout({
        workspaceId: "ws_1",
        clientToken: "t2",
        promoCode: " ",
        tier: "max",
      }),
    ).toEqual({ kind: "charged", plan: { tier: "FOUNDRY_TIER_FREE" } });
    // A blank code is not sent.
    expect(sent(2)).toEqual({
      workspaceId: "ws_1",
      clientToken: "t2",
      tier: "FOUNDRY_TIER_MAX",
    });
    expect(
      await startCheckout({
        workspaceId: "ws_1",
        clientToken: "t3",
        tier: "max",
      }),
    ).toEqual({ kind: "charged", plan: {} });
  });

  it("switches by asking for the other tier, answered with the plan", async () => {
    replies.push(json(200, { plan: { tier: "FOUNDRY_TIER_PRO" } }));
    expect(
      await startCheckout({
        workspaceId: "ws_1",
        clientToken: "t",
        tier: "max",
      }),
    ).toEqual({ kind: "charged", plan: { tier: "FOUNDRY_TIER_PRO" } });
    expect(sent(1)).toEqual({
      workspaceId: "ws_1",
      clientToken: "t",
      tier: "FOUNDRY_TIER_MAX",
    });
  });

  it("refuses to send the browser to anything but a billing page", async () => {
    replies.push(json(200, { checkoutUrl: "javascript:alert(1)" }));
    await expect(
      startCheckout({ workspaceId: "ws_1", clientToken: "t", tier: "pro" }),
    ).rejects.toThrow("not valid");
  });

  it("cancels and resumes whichever plan is held, returning it", async () => {
    replies.push(
      json(200, {
        plan: { tier: "FOUNDRY_TIER_MAX", cancelAtPeriodEnd: true },
      }),
      json(200, { plan: { tier: "FOUNDRY_TIER_MAX" } }),
      json(200, {}),
    );
    expect(await cancelPlan("ws_1")).toEqual({
      tier: "FOUNDRY_TIER_MAX",
      cancelAtPeriodEnd: true,
    });
    expect(await resumePlan("ws_1")).toEqual({ tier: "FOUNDRY_TIER_MAX" });
    expect(await resumePlan("ws_1")).toEqual({});
    expect(posts().map((c) => c.url)).toEqual([
      "/papi/v1/foundry/plan:cancel",
      "/papi/v1/foundry/plan:resume",
      "/papi/v1/foundry/plan:resume",
    ]);
    expect(sent(1)).toEqual({ workspaceId: "ws_1" });
  });

  it("opens the billing portal, or says it could not", async () => {
    replies.push(
      json(200, { portalUrl: "https://billing.stripe.test/p" }),
      json(200, {}),
      json(200, { portalUrl: "javascript:alert(1)" }),
      json(400, { code: 9, message: "billing account is not linked yet" }),
    );
    expect(await billingPortalUrl("ws_1")).toBe(
      "https://billing.stripe.test/p",
    );
    expect(posts()[0]!.url).toBe("/papi/v1/billing/portal");
    await expect(billingPortalUrl("ws_1")).rejects.toThrow(
      "Couldn’t open the billing portal.",
    );
    await expect(billingPortalUrl("ws_1")).rejects.toThrow("not valid");
    await expect(billingPortalUrl("ws_1")).rejects.toMatchObject({
      status: 400,
      code: 9,
      message: "billing account is not linked yet",
    });
  });

  it("surfaces a Pro refusal the gate can read", async () => {
    replies.push(
      json(400, {
        code: 9,
        message: "Bringing your own model key needs Foundry Pro",
        details: [
          {
            "@type": "type.googleapis.com/google.rpc.ErrorInfo",
            reason: "FOUNDRY_PRO_REQUIRED",
          },
        ],
      }),
    );
    const error = await startCheckout({
      workspaceId: "ws_1",
      clientToken: "t",
      tier: "pro",
    }).catch((e) => e);
    expect(isProRequired(error)).toBe(true);
  });
});
