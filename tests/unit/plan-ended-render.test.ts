import { createElement, type ReactElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import type { FoundryPlan } from "@/shared/wfe";
import { planKey } from "@/web/areas/workspace/plan";
import { PlanLine } from "@/web/areas/workspace/plan-ended";
import { QueuedWhy, StatusBadge } from "@/web/kit";
import { WorkspaceContext } from "@/web/ui";

// The plan in a line at the sidebar's foot (plan-ended.tsx), and what a
// queued job's badge says once the workspace's plan has ended.

const days = (n: number) => new Date(Date.now() + n * 86_400_000).toISOString();
const trial = (endsInDays: number, startsInDays = -1): FoundryPlan => ({
  tier: startsInDays > 0 ? "FOUNDRY_TIER_FREE" : "FOUNDRY_TIER_PRO",
  trial: { startsAt: days(startsInDays), endsAt: days(endsInDays) },
});
const ENDED: FoundryPlan = {
  tier: "FOUNDRY_TIER_PRO",
  ended: { at: days(-1), why: "FOUNDRY_PLAN_ENDED_WHY_TRIAL_OVER" },
};

function line(plan: FoundryPlan | undefined, { role = "owner" } = {}) {
  const client = new QueryClient();
  client.setQueryData(planKey("ws_acme"), plan);
  return renderToStaticMarkup(
    createElement(
      QueryClientProvider,
      { client },
      createElement(
        WorkspaceContext.Provider,
        { value: { id: "ws_acme", role, grantee: false } as never },
        createElement(MemoryRouter, null, createElement(PlanLine)),
      ),
    ),
  );
}

describe("the sidebar's plan line", () => {
  it("counts a trial's days, asking for a card in the last three", () => {
    expect(line(trial(11.5))).toContain("12 days of Pro left");
    expect(line(trial(11.5))).not.toContain("Add a card");
    expect(line(trial(2.5))).toMatch(/Pro ends \w+day\. <span>/);
    expect(line(trial(2.5))).toContain("Add a card");
    expect(line(trial(2.5))).toContain('href="/settings/billing"');
  });

  it("says Foundry has stopped once the plan has ended", () => {
    expect(line(ENDED)).toContain("Foundry has stopped");
    expect(line(ENDED)).toContain("Add a card");
  });

  it("says there is no plan where a trial was refused", () => {
    for (const why of [
      "FOUNDRY_PLAN_ENDED_WHY_PERSON_HAD_TRIAL",
      "FOUNDRY_PLAN_ENDED_WHY_COMPANY_HAD_TRIAL",
    ] as const)
      expect(line({ ended: { at: days(0), why } })).toContain(
        "No Foundry plan yet",
      );
  });

  it("gives a member the words without the link", () => {
    for (const plan of [trial(2.5), ENDED]) {
      const html = line(plan, { role: "member" });
      expect(html).toContain("wk-plan-line");
      expect(html).toContain("Ask an owner or admin.");
      expect(html).not.toContain("Add a card");
      expect(html).not.toContain("href");
    }
    // Nothing to ask for yet.
    expect(line(trial(11.5), { role: "member" })).not.toContain("Ask");
  });

  it("warns of an unpaid invoice, and of a cancelled plan's last days", () => {
    const paid = {
      tier: "FOUNDRY_TIER_PRO",
      currentPeriodEnd: days(2),
    } as const;
    expect(line({ ...paid, pastDue: true })).toMatch(
      /Payment due\. <span>Update card/,
    );
    expect(line({ ...paid, cancelAtPeriodEnd: true })).toContain("Resume Pro");
    expect(
      line({ ...paid, cancelAtPeriodEnd: true, nextPlanCode: "free" }),
    ).toBe("");
  });

  it("shows nothing on Free, on a paid plan, before a trial starts, or until the plan is read", () => {
    for (const plan of [
      undefined,
      { tier: "FOUNDRY_TIER_FREE" } as const,
      { tier: "FOUNDRY_TIER_PRO", currentPeriodEnd: days(10) } as const,
      trial(20, 6),
    ])
      expect(line(plan)).toBe("");
  });
});

describe("a queued job's badge", () => {
  const badge = (props: Parameters<typeof StatusBadge>[0], why?: string) => {
    const el: ReactElement = createElement(StatusBadge, props);
    return renderToStaticMarkup(
      why ? createElement(QueuedWhy.Provider, { value: why }, el) : el,
    );
  };
  it("says why it waits where the app says so, and nothing else changes", () => {
    const why = "starts when a card is added";
    expect(badge({ status: "queued" })).toContain("Queued");
    expect(badge({ status: "queued" }, why)).toContain(
      `Waiting<span class="hf-status-why">: ${why}</span>`,
    );
    // A label of its own says something else.
    expect(badge({ status: "queued", label: "Held" }, why)).toContain("Held");
    expect(badge({ status: "running" }, why)).not.toContain(why);
    expect(badge({ status: "failed" }, why)).not.toContain(why);
  });
});
