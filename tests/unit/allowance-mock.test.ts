import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import {
  FOUNDRY_AI_ALLOWANCE_USED,
  type FoundryAIAllowance,
} from "@/shared/wfe";
import { planSummary } from "@/web/areas/workspace/plan";
import { usedUpText } from "@/web/areas/workspace/usage";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { guarded } from "../../mock/routes/access";
import { setFoundryPlan, type PlanKnob } from "../../mock/routes/billing";
import { config, db, resetState } from "../../mock/state";

// The AI a plan includes, in the mock, behaves as the backend's: how much is
// used and when it starts over by the workspace's plan; what asks for AI work
// refused once it is used up, in words for who reads them; queued work that
// stops or waits; and a plan bought, or a model key, letting it go on.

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
    return (await guarded(r).handle({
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
const O = `${F}/ontologies/ont_acme_contracts`;
const DAY = 86_400_000;
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
const set = (knobs: object) => Object.assign(config, knobs);
const put = (plan: PlanKnob) => set({ foundryPlans: { ws_acme: plan } });
const usedUp = () => set({ aiUsedPermille: 1000 });
const ai = async (): Promise<FoundryAIAllowance | undefined> =>
  (await call("GET", `${F}/usage`)).body.ai;
const reason = (r: MockReply & { body: any }) => r.body.details?.[0]?.reason;
const ask = (clientToken: string, userId?: string) =>
  call("POST", `${O}/questions`, { question: "Who?", clientToken }, userId);
const buy = async () => {
  set({ checkoutCardOnFile: true });
  const r = await call("POST", "/v1/foundry/plan:checkout", {
    workspaceId: "ws_acme",
    clientToken: "buy",
    tier: "FOUNDRY_TIER_MAX",
  });
  expect(r.status).toBe(200);
};
/** A model key of the workspace's own, in force. */
const ownKey = async () => {
  set({ aiKinds: ["FOUNDRY_AI_KIND_OPENAI_COMPATIBLE"] });
  const model = { name: "qwen-big", free: {} };
  const saved = await call("PUT", `${F}/ai`, {
    provider: {
      openaiCompatible: {
        baseUrl: "https://llm.example.com/v1",
        api: "FOUNDRY_AI_COMPAT_API_CHAT_COMPLETIONS",
      },
    },
    models: { draft: model, ask: model, extract: model, verify: model },
  });
  expect(saved.status).toBe(200);
  later(5_000);
  expect((await call("GET", `${F}/ai`)).status).toBe(200);
};
const load = async () => {
  const { load } = (
    await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: `l${Date.now()}`,
    })
  ).body;
  later(10_000);
  await call("GET", `${O}/loads`);
  return load.id as string;
};

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-14T12:00:00Z"));
  vi.stubEnv("MOCK_ORIGIN", "http://127.0.0.1:4999");
  resetState();
  set({ companyResearchMs: 0, loadStepMs: 50, askStepMs: 10 });
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllEnvs();
});

describe("how much is used", () => {
  it("adds up by kind of work, the largest first, in thousandths", async () => {
    for (const used of [1, 37, 620, 999, 1000, 1340]) {
      set({ aiUsedPermille: used });
      const a = (await ai())!;
      expect(a).toMatchObject({
        usedPermille: used,
        usedUp: used >= 1000,
        ownKey: false,
      });
      const shares = a.shares!.map((s) => s.usedPermille!);
      expect(shares.reduce((n, x) => n + x, 0)).toBe(used);
      expect(shares).toEqual([...shares].sort((x, y) => y - x));
    }
  });

  it("has no shares before anything is used, and nothing where the plan can't be read", async () => {
    expect(await ai()).toMatchObject({ usedPermille: 0, shares: [] });
    set({ aiUsedPermille: null });
    const unread = (await call("GET", `${F}/usage`)).body;
    expect([unread.ai, unread.aiUnread]).toEqual([undefined, true]);
    await load();
    expect((await ask("q")).status).toBe(200);
  });

  it("is said of no workspace before it decides, nor of one refused a trial", async () => {
    usedUp();
    put({ ended: "person" });
    let said = (await call("GET", `${F}/usage`)).body;
    expect([said.ai, said.aiUnread]).toEqual([undefined, undefined]);
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_PRO");
    set({ aiAllowanceDecides: false });
    said = (await call("GET", `${F}/usage`)).body;
    expect([said.ai, said.aiUnread]).toEqual([undefined, undefined]);
    await load();
    expect((await ask("q")).status).toBe(200);
  });

  it("starts over when the plan does", async () => {
    const { plan } = (await call("GET", "/v1/foundry/plan?workspaceId=ws_acme"))
      .body;
    expect(await ai()).toMatchObject({
      period: "FOUNDRY_AI_PERIOD_BILLING",
      resetsAt: plan.currentPeriodEnd,
    });
    put({ trial: { endsInDays: 3 } });
    expect(await ai()).toMatchObject({ period: "FOUNDRY_AI_PERIOD_TRIAL" });
    expect((await ai())!.resetsAt).toBeUndefined();
    // Free's month, or what is left of it before a trial that is to start.
    put({ trial: { startsInDays: 3, endsInDays: 17 } });
    expect(await ai()).toMatchObject({
      period: "FOUNDRY_AI_PERIOD_MONTH",
      resetsAt: new Date(Date.now() + 3 * DAY).toISOString(),
    });
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE");
    expect(await ai()).toMatchObject({
      period: "FOUNDRY_AI_PERIOD_MONTH",
      resetsAt: "2026-12-01T00:00:00.000Z",
    });
  });

  it("says the workspace's own key runs its work, which is then never refused", async () => {
    await load();
    usedUp();
    await ownKey();
    expect(await ai()).toMatchObject({ ownKey: true, usedUp: true });
    expect((await ask("own")).status).toBe(200);
  });
});

describe("what it refuses once it is used up", () => {
  const PAID =
    "This workspace has used its AI for this period, so questions, Founder, loads, drafts and agents have stopped. It resets on ";

  it("is every request a model would answer, and no other", async () => {
    await load();
    usedUp();
    const refused: [string, unknown][] = [
      [`${O}/questions`, { question: "Who?", clientToken: "q" }],
      [`${F}/agent/turns`, { text: "Hello", clientToken: "t" }],
      [`${O}:generate`, { goal: "Contracts.", documentSetIds: [] }],
      [`${O}/plans:propose`, { goal: "Contracts." }],
      [`${F}/company-research`, { domain: "acme.com" }],
    ];
    for (const [path, body] of refused) {
      const r = await call("POST", path, body);
      expect([r.status, reason(r)], path).toEqual([
        400,
        FOUNDRY_AI_ALLOWANCE_USED,
      ]);
      expect(r.body.details[0].metadata).toMatchObject({
        workspace_id: "ws_acme",
        resets_at: (await ai())!.resetsAt,
      });
    }
    // Its tables are written without a model: General holds no document.
    expect(
      (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: "tables",
        })
      ).status,
    ).toBe(200);
    for (const path of [`${O}/questions`, `${O}/loads`, `${F}/agent/threads`])
      expect((await call("GET", path)).status, path).toBe(200);
  });

  it("says what the reader can do about it, by their role and the plan", async () => {
    await load();
    usedUp();
    const words = async (userId?: string) =>
      (await ask(`w${Date.now()}${userId}`, userId)).body.message as string;
    const resets = new Date((await ai())!.resetsAt!).toLocaleDateString(
      "en-GB",
      { day: "numeric", month: "long", timeZone: "UTC" },
    );
    expect(await words()).toBe(
      `${PAID}${resets}. To go on now, upgrade to Max or add your own model key.`,
    );
    expect(await words("usr_alan")).toBe(
      `${PAID}${resets}. An owner can upgrade to Max or add a model key.`,
    );
    set({ alanRole: "WORKSPACE_ROLE_ADMIN" });
    expect(await words("usr_alan")).toBe(
      `${PAID}${resets}. To go on now, upgrade to Max or ask an owner to add a model key.`,
    );
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_MAX");
    expect(await words()).toBe(
      `${PAID}${resets}. To go on now, add your own model key.`,
    );
    put({ trial: { endsInDays: 3 } });
    expect(await words()).toBe(
      "This workspace has used the AI in its trial, so questions, Founder, loads, drafts and agents have stopped. To go on now, add a card or add your own model key.",
    );
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE");
    expect(await words()).toBe(
      `${PAID}1 December. To go on now, upgrade to Pro.`,
    );
  });

  it("is said by the banner in the same words, to every role on every plan", async () => {
    await load();
    usedUp();
    for (const hold of [
      () => setFoundryPlan("ws_acme", "FOUNDRY_TIER_PRO"),
      () => setFoundryPlan("ws_acme", "FOUNDRY_TIER_MAX"),
      () => put({ trial: { endsInDays: 3 } }),
      () => put({ trial: { startsInDays: 3, endsInDays: 17 } }),
      () => setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE"),
    ]) {
      hold();
      const { plan } = (
        await call("GET", "/v1/foundry/plan?workspaceId=ws_acme")
      ).body;
      const summary = planSummary(plan);
      if (summary.state === "ended") throw new Error("the plan ended");
      for (const role of ["owner", "admin", "member"] as const) {
        set({
          alanRole:
            role === "admin" ? "WORKSPACE_ROLE_ADMIN" : "WORKSPACE_ROLE_MEMBER",
        });
        const said = await ask(
          `${summary.state}${role}`,
          role === "owner" ? undefined : "usr_alan",
        );
        expect(
          usedUpText((await ai())!, summary, role),
          `${summary.state} ${role}`,
        ).toBe(said.body.message);
      }
    }
  });

  it("is over once a plan is bought", async () => {
    await load();
    usedUp();
    expect(reason(await ask("before"))).toBe(FOUNDRY_AI_ALLOWANCE_USED);
    await buy();
    expect(await ai()).toMatchObject({ usedPermille: 0, usedUp: false });
    expect((await ask("after")).status).toBe(200);
  });
});

describe("work queued as it is used up", () => {
  it("fails a question, a message and a new draft, saying why", async () => {
    await load();
    const { question } = (await ask("q")).body;
    const sent = (
      await call("POST", `${F}/agent/turns`, {
        text: "Hello",
        clientToken: "t",
      })
    ).body;
    const { generation } = (
      await call("POST", `${O}:generate`, {
        goal: "Contracts.",
        documentSetIds: [],
      })
    ).body;
    usedUp();
    later(60_000);
    const error = expect.stringMatching(
      /^This workspace has used its AI for this period, /,
    );
    expect(
      (await call("GET", `${O}/questions/${question.id}`)).body.question,
    ).toMatchObject({ status: "failed", error });
    expect(
      (await call("GET", `${F}/agent/threads/${sent.thread.id}`)).body.turns[0],
    ).toMatchObject({ status: "failed", error });
    expect(
      (await call("GET", `${O}/generations/${generation.id}`)).body.generation,
    ).toMatchObject({ status: "ONTOLOGY_GENERATION_STATUS_FAILED", error });
  });

  it("lets the sample's draft, which no model drafts, go on", async () => {
    usedUp();
    const r = await call("POST", `${O}:generate`, { sample: "acme" });
    expect(reason(r)).not.toBe(FOUNDRY_AI_ALLOWANCE_USED);
  });
});
