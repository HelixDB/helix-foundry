import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import foundrySwagger from "../../contract/foundry.swagger.json";
import planWork from "../../contract/plan-work.json";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import {
  PLAN_ENDED,
  setFoundryPlan,
  type PlanKnob,
} from "../../mock/routes/billing";
import { config, db, resetState } from "../../mock/state";

// The mock's trials behave as the backend's: off until a test turns them on;
// the first plan read, or the first work, starts one; a workspace whose plan
// ended is refused what contract/plan-work.json lists, in the backend's
// words, and reads the rest; and its queued work waits until someone pays.

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<MockReply & { body: any }> {
  const url = new URL(path, "http://mock");
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, url.pathname);
    if (!params) continue;
    return (await r.handle({
      method,
      path: url.pathname,
      params,
      query: url.searchParams,
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no mock route for ${method} ${path}`);
}

const F = "/v1/workspaces/ws_acme/foundry";
const DAY = 86_400_000;
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
const set = (knobs: object) => Object.assign(config, knobs);
const put = (plan: PlanKnob) => set({ foundryPlans: { ws_acme: plan } });
const planOf = async () =>
  (await call("GET", "/v1/foundry/plan?workspaceId=ws_acme")).body.plan;
const research = () =>
  call("POST", `${F}/company-research`, { domain: "acme.com" });
const ended = (r: MockReply & { body: any }) =>
  r.body.details?.[0]?.reason === "FOUNDRY_PLAN_ENDED";
const pay = async () => {
  set({ checkoutCardOnFile: true });
  const r = await call("POST", "/v1/foundry/plan:checkout", {
    workspaceId: "ws_acme",
    clientToken: "pay",
  });
  expect(r.status).toBe(200);
};

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-14T12:00:00Z"));
  vi.stubEnv("MOCK_ORIGIN", "http://127.0.0.1:4999");
  resetState();
  set({ companyResearchMs: 0 });
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllEnvs();
});

describe("the mock's trial", () => {
  it("is off until a test turns it on", async () => {
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE");
    expect(await planOf()).toEqual({ tier: "FOUNDRY_TIER_FREE" });
    expect(ended(await research())).toBe(false);
    expect(await planOf()).toEqual({ tier: "FOUNDRY_TIER_FREE" });
  });

  it("starts at the first read of the plan and is over once its days are", async () => {
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE");
    set({ foundryTrialDays: 14 });
    const trial = {
      startsAt: "2026-11-14T12:00:00.000Z",
      endsAt: "2026-11-28T12:00:00.000Z",
    };
    expect(await planOf()).toEqual({ tier: "FOUNDRY_TIER_PRO", trial });
    later(14 * DAY - 1);
    // A later read starts no other.
    expect(await planOf()).toEqual({ tier: "FOUNDRY_TIER_PRO", trial });
    later(1);
    expect(await planOf()).toEqual({
      tier: "FOUNDRY_TIER_PRO",
      ended: { at: trial.endsAt, why: "FOUNDRY_PLAN_ENDED_WHY_TRIAL_OVER" },
    });
  });

  it("starts at the first work too", async () => {
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE");
    set({ foundryTrialDays: 14 });
    expect(ended(await research())).toBe(false);
    later(DAY);
    expect((await planOf()).trial.startsAt).toBe("2026-11-14T12:00:00.000Z");
  });

  it("gives a workspace on a paid plan none", async () => {
    set({ foundryTrialDays: 14 });
    const plan = await planOf();
    expect(plan.tier).toBe("FOUNDRY_TIER_PRO");
    expect(plan.trial).toBeUndefined();
  });

  it("may be scheduled, the workspace on Free until it starts", async () => {
    put({ trial: { startsInDays: 10, endsInDays: 24 } });
    const plan = await planOf();
    expect(plan.tier).toBe("FOUNDRY_TIER_FREE");
    expect(plan.trial).toEqual({
      startsAt: "2026-11-24T12:00:00.000Z",
      endsAt: "2026-12-08T12:00:00.000Z",
    });
    expect(ended(await research())).toBe(false);
    later(10 * DAY);
    expect((await planOf()).tier).toBe("FOUNDRY_TIER_PRO");
  });

  it("refuses a second one, by the person and by the company", async () => {
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE");
    set({ foundryTrialDays: 14, foundryTrialRefused: "person" });
    expect((await planOf()).ended).toEqual({
      at: "2026-11-14T12:00:00.000Z",
      why: "FOUNDRY_PLAN_ENDED_WHY_PERSON_HAD_TRIAL",
    });
    expect((await research()).body.message).toBe(
      "The owner of this workspace has already had a free trial in another one. An owner or admin can add a card to use Foundry here.",
    );
    put({ ended: "company" });
    expect((await planOf()).ended.companyDomain).toBe("example.com");
    expect((await research()).body.message).toBe(
      "Someone at example.com has already used the free trial. Ask them to invite you to their workspace, or add a card to use this one.",
    );
    // With no owner left there is no company to name.
    db.memberships.splice(
      0,
      db.memberships.length,
      ...db.memberships.map((m) =>
        m.workspaceId === "ws_acme"
          ? { ...m, role: "WORKSPACE_ROLE_ADMIN" as const }
          : m,
      ),
    );
    put({ ended: "company" });
    expect((await planOf()).ended.companyDomain).toBeUndefined();
    expect((await research()).body.message).toMatch(
      /^Someone at your company has already used the free trial\./,
    );
  });
});

describe("a workspace whose plan has ended", () => {
  it("is refused every method that starts work, and no other", async () => {
    const ops = Object.entries(
      foundrySwagger.paths as Record<
        string,
        Record<string, { operationId?: string }>
      >,
    ).flatMap(([path, methods]) =>
      Object.entries(methods).map(([method, op]) => ({
        method: method.toUpperCase() as HttpMethod,
        path,
        op: op.operationId!,
      })),
    );
    put({ ended: "trial" });
    let refused = 0;
    for (const { method, path, op } of ops) {
      const served = routes.some((r) => r.method === method && r.path === path);
      if (!served || !path.includes("{workspaceId}")) continue;
      const r = await call(
        method,
        path
          .replace("{workspaceId}", "ws_acme")
          .replace(/\{[^}]+\}/g, "nothing"),
        {},
      );
      expect(ended(r), op).toBe(planWork.includes(op));
      if (planWork.includes(op)) refused++;
    }
    expect(refused).toBeGreaterThan(35);
  });

  it("says why, with the plan page's domain, and a non-member nothing", async () => {
    put({ ended: "trial" });
    const r = await research();
    expect(r.status).toBe(400);
    expect(r.body.message).toBe(
      "Your free trial of Foundry ended on 14 November. Foundry has stopped working on new data. You can still read everything, and we keep your data for at least 60 days. An owner or admin can add a card to start it again.",
    );
    expect(r.body.details[0]).toMatchObject({
      domain: "billing.helix-db.com",
      metadata: { workspace_id: "ws_acme" },
    });
    db.users.set("usr_new", { ...db.users.get("usr_ada")!, id: "usr_new" });
    const stranger = await call(
      "POST",
      `${F}/company-research`,
      { domain: "acme.com" },
      "usr_new",
    );
    expect(ended(stranger)).toBe(false);
    expect(stranger.status).toBeGreaterThanOrEqual(400);
  });

  it("starts again once someone pays", async () => {
    put({ ended: "trial" });
    expect(ended(await research())).toBe(true);
    await pay();
    // The first read may still be the plan before.
    await planOf();
    expect((await planOf()).ended).toBeUndefined();
    expect(ended(await research())).toBe(false);
  });

  it("is where a cancelled plan's period leads, where trials are on", async () => {
    const cancel = () =>
      call("POST", "/v1/foundry/plan:cancel", { workspaceId: "ws_acme" });
    // It says so beforehand.
    expect((await cancel()).body.plan.nextPlanCode).toBe("free");
    set({ foundryPeriodEnded: true });
    expect(await planOf()).toEqual({ tier: "FOUNDRY_TIER_FREE" });
    resetState();
    set({ foundryTrialDays: 14 });
    expect((await cancel()).body.plan.nextPlanCode).toBeUndefined();
    set({ foundryPeriodEnded: true });
    expect((await planOf()).ended.why).toBe("FOUNDRY_PLAN_ENDED_WHY_PAID_OVER");
    expect((await research()).body.message).toMatch(
      /^Your Foundry plan ended on 14 November\. /,
    );
    // There is nothing left to cancel.
    expect((await cancel()).status).toBe(400);
  });

  it("isn't where a switch to Pro leads", async () => {
    set({ foundryTrialDays: 14 });
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_MAX");
    const change = (what: string, clientToken = "a") =>
      call("POST", `/v1/foundry/plan:${what}`, {
        workspaceId: "ws_acme",
        clientToken,
        tier: "FOUNDRY_TIER_PRO",
      });
    const switching = {
      tier: "FOUNDRY_TIER_MAX",
      cancelAtPeriodEnd: true,
      nextPlanCode: "pro",
    };
    expect((await change("checkout")).body.plan).toMatchObject(switching);
    const resumed = (await change("resume")).body.plan;
    expect(resumed.cancelAtPeriodEnd).toBe(false);
    expect(resumed.nextPlanCode).toBeUndefined();
    await change("checkout", "b");
    set({ foundryPeriodEnded: true });
    expect(await planOf()).toMatchObject({
      tier: "FOUNDRY_TIER_PRO",
      cancelAtPeriodEnd: false,
    });
  });

  it("is forgotten on a reset, its settings too", async () => {
    set({ foundryTrialDays: 14 });
    put({ ended: "trial" });
    expect((await planOf()).ended).toBeDefined();
    resetState();
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE");
    expect(await planOf()).toEqual({ tier: "FOUNDRY_TIER_FREE" });
  });
});

describe("work queued as a plan ends", () => {
  const O = `${F}/ontologies/ont_acme_contracts`;
  const load = async () =>
    (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: `l${Date.now()}`,
      })
    ).body.load.id as string;

  it("holds a sync until someone pays, then runs it in full", async () => {
    const { connectors } = (await call("GET", `${F}/connectors`)).body;
    const id = connectors[0].id;
    const { sync } = (await call("POST", `${F}/connectors/${id}:sync`, {}))
      .body;
    put({ ended: "trial" });
    const read = async () =>
      (await call("GET", `${F}/connector-syncs/${sync.id}`)).body.sync.status;
    later(DAY);
    expect(await read()).toBe("CONNECTOR_SYNC_STATUS_QUEUED");
    await pay();
    expect(await read()).toBe("CONNECTOR_SYNC_STATUS_QUEUED");
    later(60_000);
    expect(await read()).toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
  });

  it("holds a draft until someone pays", async () => {
    const { generation } = (
      await call("POST", `${O}:generate`, {
        goal: "Contracts.",
        documentSetIds: [],
      })
    ).body;
    put({ ended: "paid" });
    const read = async () =>
      (await call("GET", `${O}/generations/${generation.id}`)).body.generation
        .status;
    later(DAY);
    expect(await read()).toBe("ONTOLOGY_GENERATION_STATUS_QUEUED");
    await pay();
    expect(await read()).toBe("ONTOLOGY_GENERATION_STATUS_QUEUED");
    later(60_000);
    expect(await read()).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
  });

  it("holds a load until someone pays, and still runs a delete", async () => {
    set({ loadStepMs: 50 });
    const first = await load();
    later(10_000);
    const status = async (id: string) =>
      (await call("GET", `${O}/loads/${id}`)).body.load?.status;
    expect(await status(first)).toBe("ready");
    const second = await load();
    later(10_000);
    expect(await status(second)).toBe("ready");
    const third = await load();
    put({ ended: "trial" });
    later(DAY);
    expect(await status(third)).toBe("writing");
    await pay();
    later(10_000);
    expect(await status(third)).toBe("ready");
    put({ ended: "trial" });
    expect((await call("DELETE", `${O}/loads/${second}`)).status).toBe(200);
    later(10_000);
    expect(await status(second)).not.toBe("deleting");
  });

  it("fails a question and a message that waited, saying why", async () => {
    set({ loadStepMs: 50 });
    await load();
    later(10_000);
    expect((await call("GET", `${O}/loads`)).status).toBe(200);
    const { question } = (
      await call("POST", `${O}/questions`, {
        question: "How many customers?",
        clientToken: "q",
      })
    ).body;
    const sent = (
      await call("POST", `${F}/agent/turns`, {
        text: "Hello",
        clientToken: "t",
      })
    ).body;
    put({ ended: "trial" });
    later(60_000);
    expect(
      (await call("GET", `${O}/questions/${question.id}`)).body.question,
    ).toMatchObject({ status: "failed", error: PLAN_ENDED });
    const thread = (await call("GET", `${F}/agent/threads/${sent.thread.id}`))
      .body;
    expect(thread.turns[0]).toMatchObject({
      status: "failed",
      error: PLAN_ENDED,
    });
  });
});
