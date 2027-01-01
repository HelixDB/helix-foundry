import { beforeEach, describe, expect, it, vi } from "vitest";
import { contractErrors } from "../../mock/agent-contract";
import {
  AREAS_ONTOLOGY,
  AREAS_SPLIT,
  AREAS_WHOLE,
  CONTRACTS_SPLIT,
  seedSubgraphFixture,
} from "../../mock/fixtures/subgraphs";
import { routes } from "../../mock/routes";
import { seedOntology } from "../../mock/routes/ontologies";
import { draftsEnded, ontologyVersion } from "../../mock/routes/ontology";
import {
  proposePlan,
  proposeSplit,
  type PlanSource,
} from "../../mock/routes/ontology-agent";
import { readAgentBundle } from "@/web/areas/ontology/model";
import { config, db, resetState } from "../../mock/state";
import {
  compileTemplate,
  matchTemplate,
  type HttpMethod,
} from "@/shared/route-template";
import type * as wfe from "@/shared/wfe";

// The mock's subgraph plan routes, as the WFE checks them before a plan is
// read or written: the ontology, the deployment's flag, then an owner or
// admin for every write; and the advice's checks of its goal.

const W = "/v1/workspaces/ws_acme/foundry",
  O = `${W}/ontologies/ont_acme_contracts`,
  ADVISE = `${W}/ontology-plans:advise`;

async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  user = "usr_ada",
) {
  const url = new URL(path, "http://mock");
  for (const r of routes) {
    const params =
      r.method === method &&
      matchTemplate(compileTemplate(r.path), url.pathname);
    if (params)
      return (await r.handle({
        method,
        path: url.pathname,
        params,
        query: url.searchParams,
        body,
        principal: { user: db.users.get(user)!, sessionId: "s" },
      })) as { status: number; body: any };
  }
  throw new Error(`Missing mock route: ${method} ${path}`);
}

const draft: wfe.DraftPlan = {
  goal: "Contracts and their invoices.",
  entries: [
    {
      name: "billing",
      description: "The invoices customers are billed.",
      uses: ["core"],
      sources: [{ table: { connectorId: "con_stripe", table: "invoices" } }],
      mode: "redraft",
    },
  ],
};
// Each route with a body it takes, by who may call it.
const reads: [HttpMethod, string, unknown][] = [
  ["GET", `${O}/plans/pln_1`, undefined],
];
const writes: [HttpMethod, string, unknown][] = [
  ["POST", `${O}/plans:propose`, { goal: "Contracts." }],
  ["POST", `${O}/versions/ver_seed_3/subgraphs:propose`, {}],
  [
    "POST",
    `${O}/plans`,
    { plan: draft } satisfies wfe.CreateOntologyPlanRequest,
  ],
  [
    "PATCH",
    `${O}/plans/pln_1`,
    { revision: 1, plan: draft } satisfies wfe.UpdateOntologyPlanRequest,
  ],
  [
    "POST",
    `${O}/plans/pln_1:run`,
    { revision: 1, pause: {} } satisfies wfe.RunOntologyPlanRequest,
  ],
  [
    "POST",
    `${O}/versions/ver_seed_3/subgraphs/core:verify`,
    { digest: "sha256:00" } satisfies wfe.VerifyOntologySubgraphRequest,
  ],
];
const advise = (goal: unknown, user?: string) =>
  call("POST", ADVISE, { goal, connectorIds: [] }, user);

beforeEach(() => resetState());

describe("the subgraph plan routes", () => {
  it("are NOT_FOUND on an ontology the workspace lacks", async () => {
    for (const [method, path, body] of [...reads, ...writes])
      expect(
        (await call(method, path.replace("ont_acme_contracts", "ont_x"), body))
          .status,
        `${method} ${path}`,
      ).toBe(404);
  });

  it("are refused with FOUNDRY_SUBGRAPH_SPLIT_OFF while the deployment doesn't split, but for reading, pausing and cancelling a plan", async () => {
    Object.assign(config, { subgraphSplit: false });
    const run = (body: object) =>
      ["POST", `${O}/plans/pln_1:run`, { revision: 1, ...body }] as const;
    for (const [method, path, body] of [
      ...writes.filter(([, path]) => !path.endsWith(":run")),
      run({ confirm: {} }),
      run({ continue: {} }),
      ["POST", ADVISE, { goal: "Contracts." }] as const,
    ]) {
      const off = await call(method, path, body);
      expect([off.status, off.body.code], `${method} ${path}`).toEqual([
        400, 9,
      ]);
      expect(off.body.details[0].reason).toBe(
        "FOUNDRY_SUBGRAPH_SPLIT_OFF" satisfies wfe.OntologyPlanReason,
      );
    }
    // These reach the plan, which this ontology lacks.
    for (const [method, path, body] of [
      ...reads,
      run({ pause: {} }),
      run({ cancel: {} }),
    ])
      expect((await call(method, path, body)).status, `${method} ${path}`).toBe(
        404,
      );
  });

  it("take writes from owners and admins only, and reads from any member", async () => {
    for (const [method, path, body] of writes)
      expect(
        (await call(method, path, body, "usr_alan")).status,
        `${method} ${path}`,
      ).toBe(403);
    for (const [method, path, body] of reads)
      expect((await call(method, path, body, "usr_alan")).status).toBe(404);
  });

  it("find no plan to read or change by an id the ontology lacks", async () => {
    for (const [method, path, body] of [...reads, ...writes].filter(([, p]) =>
      p.includes("/plans/pln_1"),
    ))
      expect(
        (await call(method, path, body)).body.message,
        `${method} ${path}`,
      ).toBe("plan not found");
    for (const path of [
      `${O}/versions/ver_x/subgraphs:propose`,
      `${O}/versions/ver_x/subgraphs/core:verify`,
    ])
      expect((await call("POST", path, {})).body.message, path).toBe(
        "ontology version not found",
      );
    // A version that isn't split has no subgraph to verify.
    const unsplit = await call(
      "POST",
      `${O}/versions/ver_seed_3/subgraphs/core:verify`,
      { digest: "sha256:00" },
    );
    expect([unsplit.status, unsplit.body.message]).toEqual([
      404,
      'this version has no subgraph called "core"',
    ]);
  });
});

// An Acme ontology with no version yet, on its own database.
const FRESH = "ont_acme_fresh",
  F = `${W}/ontologies/${FRESH}`,
  A = `${W}/ontologies/${AREAS_ONTOLOGY}`;
function seedFresh() {
  seedOntology({
    id: FRESH,
    workspaceId: "ws_acme",
    name: "Fresh",
    projectId: "prj_acme_prod",
    tenantId: "ten_acme_fresh",
    databaseName: "fresh",
    clientToken: "seed-fresh",
    createdAt: "2026-12-01T09:00:00.000Z",
    deletedAt: null,
  });
}
const generation = async (path: string, id: string) =>
  (await call("GET", `${path}/generations/${id}`)).body
    .generation as wfe.OntologyGeneration;
const ontology = async (id: string) =>
  (
    (await call("GET", `${W}/ontologies`)).body as wfe.ListOntologiesResponse
  ).ontologies!.find((o) => o.id === id)!;

describe("proposing a plan", () => {
  beforeEach(seedFresh);

  it("queues a planning generation that stores the agent's plan, proposed, and drafts no version", async () => {
    Object.assign(config, { ontologyStepMs: 0 });
    const queued = await call("POST", `${F}/plans:propose`, {
      goal: "Payments and the shop's orders.",
      loadWhenDone: true,
    } satisfies wfe.ProposeOntologyPlanRequest);
    expect(queued.status).toBe(200);
    const g = queued.body.generation as wfe.OntologyGeneration;
    expect(g).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      title: "Plan subgraphs",
      goal: "Payments and the shop's orders.",
      propose: { kind: "draft", proposedPlanId: "", versionId: "" },
      planStep: null,
    });
    expect(g.tables!.length).toBeGreaterThan(0);

    const done = await generation(F, g.id);
    expect(done.status).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
    expect(done.resultVersionId).toBe("");
    const planId = done.propose!.proposedPlanId!;
    // It drafted nothing, so no agent waiting on a draft fires.
    expect(draftsEnded(FRESH)).toEqual([]);
    expect(planId).not.toBe("");
    const proposal = JSON.parse(done.proposal!) as wfe.AgentPlanResult;
    expect(contractErrors("plan_result", proposal)).toEqual([]);
    expect(proposal.status).toBe("done");

    const listed = (await call("GET", `${F}/generations`)).body
      .generations as wfe.OntologyGeneration[];
    expect(listed[0]!.proposal).toBeUndefined();
    expect(listed[0]!.propose!.proposedPlanId).toBe(planId);

    const plan = (await call("GET", `${F}/plans/${planId}`)).body
      .plan as wfe.OntologyPlan;
    expect(plan).toMatchObject({
      state: "proposed",
      baseVersionId: "",
      proposedByGenerationId: g.id,
      loadWhenDone: true,
    });
    expect(plan.plan!.goal).toBe("Payments and the shop's orders.");
    // One entry per agent subgraph, each source a table the request read.
    const draft = proposal.status === "done" ? proposal.draft! : null;
    expect(plan.plan!.entries.map((e) => e.name)).toEqual(
      draft!.subgraphs.map((s) => s.name),
    );
    for (const e of plan.plan!.entries) {
      expect(e.mode).toBe("draft");
      for (const s of e.sources)
        expect(g.tables).toContainEqual({
          connectorId: s.table!.connectorId,
          table: s.table!.table,
        });
    }
    expect(plan.estimate!.measured).toBe(false);
    expect((await ontology(FRESH)).livePlan).toEqual({
      id: planId,
      state: "proposed",
      entryName: "",
    });
    // Its draft never counts as a draft that ended.
    expect(
      (await call("GET", `${F}/versions`)).body.versions as unknown[],
    ).toEqual([]);
  });

  it("keeps the engine's failed result when the agent fails", async () => {
    Object.assign(config, { ontologyStepMs: 0, ontologyOutcome: "fail" });
    const g = (await call("POST", `${F}/plans:propose`, { goal: "Payments." }))
      .body.generation as wfe.OntologyGeneration;
    const failed = await generation(F, g.id);
    expect(failed.status).toBe("ONTOLOGY_GENERATION_STATUS_FAILED");
    expect(failed.error).not.toBe("");
    expect(failed.propose!.proposedPlanId).toBe("");
    const proposal = JSON.parse(failed.proposal!);
    expect(contractErrors("plan_result", proposal)).toEqual([]);
    expect(proposal).toMatchObject({ status: "failed", error: failed.error });
    expect((await ontology(FRESH)).livePlan).toBeUndefined();
  });

  it("is one live generation of the ontology, as a draft is", async () => {
    const first = await call("POST", `${F}/plans:propose`, {});
    expect(first.status).toBe(200);
    for (const path of [`${F}/plans:propose`, `${F}:generate`])
      expect((await call("POST", path, {})).body).toMatchObject({
        code: 6,
        message: expect.stringContaining("already queued"),
      });
  });

  it("checks its goal, its sources and the ontology's newest version", async () => {
    expect(
      (await call("POST", `${F}/plans:propose`, { goal: "é".repeat(2001) }))
        .body.message,
    ).toBe("goal is longer than 2000 characters");
    expect(
      (
        await call("POST", `${F}/plans:propose`, {
          noConnectors: true,
          connectorIds: ["conn_acme_stripe"],
        })
      ).body.message,
    ).toBe("connector_ids must be empty with no_connectors");
    expect(
      (await call("POST", `${F}/plans:propose`, { noConnectors: true })).body,
    ).toMatchObject({
      code: 9,
      message: expect.stringContaining(
        "connect your data or upload documents first",
      ),
    });
    expect(
      (
        await call("POST", `${F}/plans:propose`, {
          connectorIds: ["conn_missing"],
        })
      ).status,
    ).toBe(404);
    const unsplit = await call("POST", `${O}/plans:propose`, {});
    expect(unsplit.body.details[0].reason).toBe(
      "FOUNDRY_SUBGRAPH_BASE_UNSPLIT" satisfies wfe.OntologyPlanReason,
    );
    seedSubgraphFixture();
    const split = await call("POST", `${A}/plans:propose`, {});
    expect(split.body.details[0].reason).toBe(
      "FOUNDRY_SUBGRAPH_BASE_SPLIT" satisfies wfe.OntologyPlanReason,
    );
  });
});

describe("the mock's agent plan", () => {
  const table = (
    id: string,
    group: string,
    references: string[] = [],
  ): PlanSource => ({ id, kind: "table", name: id, group, references });

  it("drafts what two groups reference first, as core, used by its referrers", () => {
    const result = proposePlan(
      [
        table("customers", "billing"),
        table("invoices", "billing", ["customers"]),
        table("tickets", "Support desk", ["customers"]),
        table("shifts", "staffing"),
      ],
      30,
    );
    expect(contractErrors("plan_result", result)).toEqual([]);
    expect(result.draft.suggest).toBe("plan");
    expect(
      result.draft.subgraphs.map((s) => [s.name, s.uses, s.sources]),
    ).toEqual([
      ["core", [], ["customers"]],
      ["billing", ["core"], ["invoices"]],
      ["support_desk", ["core"], ["tickets"]],
      ["staffing", [], ["shifts"]],
    ]);
    expect(result.draft.reason).toContain("beyond core");
  });

  it("suggests one draft for one group, splits a group over the cap and merges past 16", () => {
    const one = proposePlan([table("a", "shop"), table("b", "shop")], 30);
    expect(one.draft.suggest).toBe("one_draft");
    expect(one.draft.subgraphs).toHaveLength(1);

    const over = proposePlan(
      ["a", "b", "c"].map((id) => table(id, "shop")),
      2,
    );
    expect(over.draft.subgraphs.map((s) => [s.name, s.sources])).toEqual([
      ["shop", ["a", "b"]],
      ["shop_2", ["c"]],
    ]);
    expect(over.findings).toContainEqual({
      kind: "over_cap_split",
      subgraph: "shop",
      into: ["shop", "shop_2"],
      units: 3,
    });

    const many = proposePlan(
      Array.from({ length: 18 }, (_, i) => table(`t${i}`, `g${i}`)),
      30,
    );
    expect(contractErrors("plan_result", many)).toEqual([]);
    expect(many.draft.subgraphs).toHaveLength(16);
    expect(many.draft.subgraphs.at(-1)!.sources).toEqual(["t15", "t16", "t17"]);
    expect(
      many.findings.filter((f) => f.kind === "too_many_subgraphs"),
    ).toHaveLength(2);
  });

  it("names groups as subgraphs: lower-case identifiers, never reserved, never twice", () => {
    const result = proposePlan(
      [
        table("a", "123 Sales!"),
        table("b", "core"),
        table("c", "sales"),
        table("d", "∅"),
      ],
      30,
    );
    expect(result.draft.subgraphs.map((s) => s.name)).toEqual([
      "sales",
      expect.stringMatching(/^core/),
      "sales_2",
      "part",
    ]);
  });
});

describe("a person's plan over a split version", () => {
  beforeEach(() => seedSubgraphFixture());
  const add = (
    entry: Partial<wfe.PlanEntry> = {},
    extra: Partial<wfe.DraftPlan> = {},
  ): wfe.CreateOntologyPlanRequest => ({
    plan: {
      goal: "Refunds.",
      entries: [
        {
          name: "refunds",
          description: "Refunds of invoices.",
          uses: ["core"],
          sources: [
            { table: { connectorId: "conn_acme_stripe", table: "refunds" } },
          ],
          mode: "draft",
          ...entry,
        },
      ],
      ...extra,
    },
  });

  it("gives each subgraph of a version read alone the sources its mappings and routes read", async () => {
    const v = (await call("GET", `${A}/versions/${AREAS_SPLIT}`)).body
      .version as wfe.OntologyVersion;
    const sources = Object.fromEntries(
      v.subgraphs!.map((s) => [s.name, s.sources]),
    );
    expect(sources.core).toContainEqual({
      table: { connectorId: "conn_acme_stripe", table: "customers" },
    });
    expect(sources.billing).toContainEqual({
      table: { connectorId: "conn_acme_stripe", table: "invoices" },
    });
    const listed = (await call("GET", `${A}/versions`)).body
      .versions as wfe.OntologyVersion[];
    expect(listed[0]!.subgraphs![0]!.sources).toBeUndefined();
  });

  it("stores an Add, proposed and estimated, over the newest version, and a new one replaces it", async () => {
    const first = await call("POST", `${A}/plans`, add());
    expect(first.status).toBe(200);
    const plan = first.body.plan as wfe.OntologyPlan;
    expect(plan).toMatchObject({
      state: "proposed",
      baseVersionId: AREAS_SPLIT,
      proposedByGenerationId: "",
      createdByUserId: "usr_ada",
      estimate: { usdMicros: "250000", ceilingUsdMicros: "375000" },
    });
    expect((await ontology(AREAS_ONTOLOGY)).livePlan).toMatchObject({
      id: plan.id,
      state: "proposed",
    });
    const second = await call("POST", `${A}/plans`, add({ name: "credits" }));
    expect(second.status).toBe(200);
    expect((await call("GET", `${A}/plans/${plan.id}`)).body.plan.state).toBe(
      "cancelled",
    );
    expect((await ontology(AREAS_ONTOLOGY)).livePlan!.id).toBe(
      second.body.plan.id,
    );
  });

  it("expands a redraft with its dependents", async () => {
    const plan = (
      await call(
        "POST",
        `${A}/plans`,
        add(
          {
            name: "core",
            description: "Customers and the contracts signed with them.",
            uses: [],
            mode: "redraft",
            sources: [
              {
                table: { connectorId: "conn_acme_stripe", table: "customers" },
              },
            ],
          },
          { includeDependents: true },
        ),
      )
    ).body.plan as wfe.OntologyPlan;
    expect(plan.plan!.entries.map((e) => [e.name, e.mode])).toEqual([
      ["core", "redraft"],
      ["billing", "redraft"],
    ]);
  });

  it("refuses a plan the checks refuse, a missing plan, and an ontology without a split newest finished version", async () => {
    expect((await call("POST", `${A}/plans`, {})).body.message).toBe(
      "plan is required",
    );
    const bad = await call("POST", `${A}/plans`, add({ uses: ["later"] }));
    expect(bad.status).toBe(400);
    expect(bad.body.code).toBe(3);
    expect(bad.body.message).toContain("later");
    expect(
      (await call("POST", `${A}/plans`, add({ name: "core" }))).status,
    ).toBe(400);
    seedFresh();
    expect((await call("POST", `${F}/plans`, add())).body).toMatchObject({
      code: 9,
      message: expect.stringContaining("no finished version yet"),
    });
    expect(
      (await call("POST", `${O}/plans`, add())).body.details[0].reason,
    ).toBe("FOUNDRY_SUBGRAPH_BASE_UNSPLIT" satisfies wfe.OntologyPlanReason);
  });

  it("expires a proposed plan after 7 days", async () => {
    const plan = (await call("POST", `${A}/plans`, add())).body
      .plan as wfe.OntologyPlan;
    const later = Date.parse(plan.expiresAt!) + 1;
    const spy = vi.spyOn(Date, "now").mockReturnValue(later);
    try {
      expect((await ontology(AREAS_ONTOLOGY)).livePlan).toBeUndefined();
      expect((await call("GET", `${A}/plans/${plan.id}`)).body.plan.state).toBe(
        "expired",
      );
    } finally {
      spy.mockRestore();
    }
  });
});

describe("the plan advice", () => {
  it('suggests planning, with the domains the goal spans, under `planAdvice: "plan"`', async () => {
    Object.assign(config, { planAdvice: "plan" });
    expect((await advise("Sales, support and staffing.")).body).toEqual({
      suggest: "ONTOLOGY_PLAN_SUGGESTION_PLAN",
      reason: "The goal spans sales, support and staffing.",
    });
  });

  it("answers one draft with no reason, as the WFE does when it has no advice", async () => {
    const answer = await advise("Contracts, invoices and support tickets.");
    expect(answer).toEqual({
      status: 200,
      body: { suggest: "ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT", reason: "" },
    });
  });

  it("needs a goal of at most 2000 characters, and an owner or admin", async () => {
    for (const goal of [undefined, "", "   ", 7])
      expect((await advise(goal)).body.message).toBe("goal is required");
    expect((await advise("é".repeat(2000))).status).toBe(200);
    expect((await advise("é".repeat(2001))).body).toMatchObject({
      code: 3,
      message: "goal is longer than 2000 characters",
    });
    expect((await advise("Contracts.", "usr_alan")).status).toBe(403);
  });
});

describe("the ontologies list", () => {
  it("says whether the deployment drafts subgraphs", async () => {
    const plans = async () =>
      (
        (await call("GET", `${W}/ontologies`))
          .body as wfe.ListOntologiesResponse
      ).subgraphPlans;
    expect(await plans()).toBe(true);
    Object.assign(config, { subgraphSplit: false });
    expect(await plans()).toBe(false);
  });
});

describe("running a plan", () => {
  beforeEach(() => {
    seedFresh();
    Object.assign(config, { ontologyStepMs: 0 });
  });
  const stripe = (t: string): wfe.PlanSourceRef => ({
    table: { connectorId: "conn_acme_stripe", table: t },
  });
  const TWO: wfe.DraftPlan = {
    goal: "Customers and their invoices.",
    entries: [
      {
        name: "core",
        description: "Customers.",
        sources: [stripe("customers")],
        mode: "draft",
      },
      {
        name: "billing",
        description: "Invoices.",
        uses: ["core"],
        sources: [stripe("invoices")],
        mode: "draft",
      },
    ],
  };
  const get = async (planId: string, at = F) =>
    (await call("GET", `${at}/plans/${planId}`)).body.plan as wfe.OntologyPlan;
  const run = (
    planId: string,
    body: Omit<wfe.RunOntologyPlanRequest, "revision">,
    revision: number,
    user?: string,
    at = F,
  ) => call("POST", `${at}/plans/${planId}:run`, { ...body, revision }, user);
  /** A proposed plan over no version, as the agent's proposal leaves it, then TWO. */
  async function proposed(
    knobs: Record<string, unknown> = {},
    plan: wfe.DraftPlan = TWO,
  ): Promise<wfe.OntologyPlan> {
    Object.assign(config, { ontologyStepMs: 0, ontologyOutcome: "succeed" });
    const g = (await call("POST", `${F}/plans:propose`, { goal: TWO.goal }))
      .body.generation as wfe.OntologyGeneration;
    const planId = (await generation(F, g.id)).propose!.proposedPlanId!;
    const read = await get(planId);
    const patched = await call("PATCH", `${F}/plans/${planId}`, {
      revision: read.revision!,
      plan,
    } satisfies wfe.UpdateOntologyPlanRequest);
    expect(patched.status).toBe(200);
    Object.assign(config, knobs);
    return patched.body.plan;
  }
  const newest = async (at = F) =>
    (
      (await call("GET", `${at}/versions`)).body
        .versions as wfe.OntologyVersion[]
    )[0]!;

  it("edits a proposed plan at its revision, checked as a new plan is", async () => {
    const plan = await proposed();
    expect(plan.plan!.entries.map((e) => e.name)).toEqual(["core", "billing"]);
    expect(plan.estimate).toMatchObject({
      usdMicros: "500000",
      ceilingUsdMicros: "750000",
    });
    const stale = await call("PATCH", `${F}/plans/${plan.id}`, {
      revision: plan.revision! - 1,
      plan: TWO,
    });
    expect([stale.status, stale.body.code]).toEqual([400, 9]);
    expect(stale.body.details[0].reason).toBe(
      "FOUNDRY_SUBGRAPH_PLAN_STALE" satisfies wfe.OntologyPlanReason,
    );
    expect(stale.body.message).toBe(
      "this plan changed since you read it: reload it and try again",
    );
    const bad = await call("PATCH", `${F}/plans/${plan.id}`, {
      revision: plan.revision,
      plan: { entries: [...TWO.entries].reverse() },
    });
    expect([bad.status, bad.body.code, bad.body.message]).toEqual([
      400,
      3,
      "billing uses core, which comes later in the plan: move core first",
    ]);
    expect(
      (await call("PATCH", `${F}/plans/${plan.id}`, { revision: 1 })).body
        .message,
    ).toBe("plan is required");
    expect(
      (
        await call("PATCH", `${F}/plans/plan_none`, {
          revision: 1,
          plan: TWO,
        })
      ).status,
    ).toBe(404);
  });

  it("holds before its next step while the workspace's AI is used up, and goes on by itself", async () => {
    vi.useFakeTimers({ toFake: ["Date"], now: Date.now() });
    try {
      const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
      const plan = await proposed({ ontologyStepMs: 1000 });
      Object.assign(config, { aiUsedPermille: 1000 });
      const refused = await run(plan.id, { confirm: {} }, plan.revision!);
      expect(refused.body.details[0].reason).toBe("FOUNDRY_AI_ALLOWANCE_USED");
      Object.assign(config, { aiUsedPermille: 999 });
      const confirmed = await run(
        plan.id,
        { confirm: { reviewAfterFirst: false } },
        plan.revision!,
      );
      expect(confirmed.status).toBe(200);
      later(1100);
      expect(
        await generation(F, confirmed.body.plan.steps[0].generationId),
      ).toMatchObject({ status: "ONTOLOGY_GENERATION_STATUS_RUNNING" });
      // Used up while the first step runs: it finishes, and the next waits.
      Object.assign(config, { aiUsedPermille: 1000 });
      later(10_000);
      const held = await get(plan.id);
      expect(held).toMatchObject({
        state: "holding",
        holdReason: "allowance",
        holdEntry: 1,
        holdDetail: expect.stringMatching(
          /^This workspace has used its AI for this period, .* An owner can /,
        ),
      });
      expect(held.steps).toHaveLength(1);
      // For longer than any period lasts.
      expect(Date.parse(held.expiresAt!) - Date.now()).toBeGreaterThan(
        44 * 24 * 60 * 60 * 1000,
      );
      const no = await run(plan.id, { continue: {} }, held.revision!);
      expect(no.body.details[0].reason).toBe("FOUNDRY_AI_ALLOWANCE_USED");
      // There is more: it goes on by itself.
      Object.assign(config, { aiUsedPermille: 0 });
      const going = await get(plan.id);
      expect(going.state).toBe("running");
      expect(going.steps).toHaveLength(2);
      // Used up before the step started: it waits in the queue.
      Object.assign(config, { aiUsedPermille: 1000 });
      later(60_000);
      expect(await generation(F, going.steps![1]!.generationId)).toMatchObject({
        status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      });
      expect((await get(plan.id)).state).toBe("running");
      Object.assign(config, { aiUsedPermille: 0 });
      for (let i = 0; i < 4; i++) {
        later(5_000);
        await generation(F, going.steps![1]!.generationId);
      }
      expect((await get(plan.id)).state).toBe("done");
    } finally {
      vi.useRealTimers();
    }
  });

  // A plan made while the flag was on keeps other writers out until it
  // ends: with the flag off it is still shown, read, paused and cancelled.
  it("leaves a live plan to be seen and ended with the flag off", async () => {
    const plan = await proposed();
    const confirmed = await run(plan.id, { confirm: {} }, plan.revision!);
    expect(confirmed.status).toBe(200);
    Object.assign(config, { subgraphSplit: false });
    const held = await get(plan.id);
    expect(held.state).toBe("holding");
    expect((await ontology(FRESH)).livePlan?.id).toBe(plan.id);
    const refused = await run(plan.id, { continue: {} }, held.revision!);
    expect(refused.body.details[0].reason).toBe(
      "FOUNDRY_SUBGRAPH_SPLIT_OFF" satisfies wfe.OntologyPlanReason,
    );
    const cancelled = await run(plan.id, { cancel: {} }, held.revision!);
    expect(cancelled.status).toBe(200);
    expect(cancelled.body.plan.state).toBe("cancelled");
    expect((await ontology(FRESH)).livePlan).toBeUndefined();
  });

  // Continue is the resume, and writes the hold its move leads to: a
  // review past the ceiling continues to the ceiling's hold, whose Raise
  // goes on.
  it("continues a review past the ceiling to the ceiling's hold", async () => {
    const plan = await proposed();
    await run(plan.id, { confirm: { maxUsdMicros: "100000" } }, plan.revision!);
    const review = await get(plan.id);
    expect([review.holdReason, review.spentUsdMicros]).toEqual([
      "review",
      "250000",
    ]);
    const ceiling = await run(plan.id, { continue: {} }, review.revision!);
    expect(ceiling.status).toBe(200);
    expect(ceiling.body.plan).toMatchObject({
      state: "holding",
      holdReason: "ceiling",
      holdEntry: 1,
      pauseRequested: false,
    });
    expect(ceiling.body.plan.steps).toHaveLength(1);
    const again = await run(
      plan.id,
      { continue: {} },
      ceiling.body.plan.revision,
    );
    // Without an amount, as nobody is told one, it goes up by half.
    expect(again.status).toBe(200);
    expect(again.body.plan).toMatchObject({ maxUsdMicros: "375001" });
    expect(again.body.plan.steps).toHaveLength(2);
  });

  it("drafts each entry in turn, holds for review after the first, and leaves a last version no load takes for review", async () => {
    const plan = await proposed();
    const confirmed = await run(
      plan.id,
      { confirm: { loadWhenDone: true } },
      plan.revision!,
    );
    expect(confirmed.status).toBe(200);
    expect(confirmed.body.plan).toMatchObject({
      state: "running",
      driverUserId: "usr_ada",
      reviewAfterFirst: true,
      maxUsdMicros: "750000",
      loadWhenDone: true,
      expiresAt: null,
    });
    const queued = confirmed.body.plan.steps as wfe.PlanStep[];
    expect(queued).toHaveLength(1);
    const step0 = await generation(F, queued[0]!.generationId);
    expect(step0).toMatchObject({
      title: "Draft core",
      goal: TWO.goal,
      tables: [{ connectorId: "conn_acme_stripe", table: "customers" }],
      baseVersionId: "",
      planStep: { planId: plan.id, entry: 0, mode: "draft", subgraph: "core" },
    });

    const held = await get(plan.id);
    expect(held).toMatchObject({
      state: "holding",
      holdReason: "review",
      holdEntry: 0,
      spentUsdMicros: "250000",
    });
    expect(held.steps![0]).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      finished: true,
      spentUsdMicros: "250000",
    });
    expect(held.headVersionId).toBe(held.steps![0]!.resultVersionId);
    const first = await newest();
    expect(first.id).toBe(held.headVersionId);
    expect(first.subgraphs!.map((s) => s.name)).toEqual(["core"]);
    expect((await ontology(FRESH)).livePlan).toEqual({
      id: plan.id,
      state: "holding",
      holdReason: "review",
      entryName: "core",
    });
    // Its hold expires after 14 days.
    expect(Date.parse(held.expiresAt!) - Date.now()).toBeGreaterThan(
      13 * 24 * 60 * 60 * 1000,
    );

    const resumed = await run(plan.id, { continue: {} }, held.revision!);
    expect(resumed.status).toBe(200);
    const step1 = await generation(
      F,
      (resumed.body.plan.steps as wfe.PlanStep[])[1]!.generationId,
    );
    expect(step1).toMatchObject({
      title: "Draft billing",
      baseVersionId: first.id,
      planStep: { entry: 1, subgraph: "billing" },
      // What its head's generation read, beside its own, as StepInput
      // unions them.
      tables: [
        { connectorId: "conn_acme_stripe", table: "customers" },
        { connectorId: "conn_acme_stripe", table: "invoices" },
      ],
    });
    const done = await get(plan.id);
    expect(done).toMatchObject({ state: "done", spentUsdMicros: "500000" });
    const last = await newest();
    expect(last.id).toBe(done.headVersionId);
    expect(last.subgraphs!.map((s) => s.name).sort()).toEqual([
      "billing",
      "core",
    ]);
    // Asked to load when done, but billing's invoices refer to tables no
    // entry read, so its draft asks questions: no load takes it, and
    // nothing is made current.
    const stored = (await call("GET", `${F}/versions/${last.id}`)).body
      .version as wfe.OntologyVersion;
    // Read alone, the last version names every subgraph's sources, so a
    // redraft over it starts from them.
    expect(
      Object.fromEntries(stored.subgraphs!.map((s) => [s.name, s.sources])),
    ).toEqual({
      core: [
        { table: { connectorId: "conn_acme_stripe", table: "customers" } },
      ],
      billing: [
        { table: { connectorId: "conn_acme_stripe", table: "invoices" } },
      ],
    });
    expect((stored.definition as { status?: string }).status).toBe(
      "needs_input",
    );
    const o = await ontology(FRESH);
    expect(o.currentVersionId).toBeFalsy();
    expect(o.livePlan).toBeUndefined();
    expect((await call("GET", `${F}/loads`)).body.loads ?? []).toEqual([]);
  });

  it("makes its last version current and loads it when done, as asked", async () => {
    const plan = await proposed(
      {},
      {
        goal: "Customers and the promotions they use.",
        entries: [
          {
            name: "core",
            description: "Customers and coupons.",
            sources: [stripe("customers"), stripe("coupons")],
            mode: "draft",
          },
          {
            name: "promos",
            description: "Promotion codes.",
            uses: ["core"],
            sources: [stripe("promotion_codes")],
            mode: "draft",
          },
        ],
      },
    );
    await run(
      plan.id,
      { confirm: { reviewAfterFirst: false, loadWhenDone: true } },
      plan.revision!,
    );
    const done = await get(plan.id);
    expect(done.state).toBe("done");
    const o = await ontology(FRESH);
    expect(o.currentVersionId).toBe(done.headVersionId);
    const loads = (await call("GET", `${F}/loads`)).body
      .loads as wfe.FoundryLoad[];
    expect(loads.map((l) => l.versionId)).toEqual([done.headVersionId]);
  });

  it("refuses confirms, continues, pauses and cancels the backend refuses", async () => {
    const plan = await proposed();
    const r = plan.revision!;
    const stale = await run(plan.id, { confirm: {} }, r - 1);
    expect(stale.body.details[0].reason).toBe("FOUNDRY_SUBGRAPH_PLAN_STALE");
    expect(
      (await run(plan.id, { confirm: { maxUsdMicros: "0" } }, r)).body,
    ).toMatchObject({ code: 3, message: "max_usd_micros must be positive" });
    expect((await run(plan.id, { continue: {} }, r)).body.message).toBe(
      "only a plan that holds can be continued",
    );
    expect((await run(plan.id, { pause: {} }, r)).body.message).toBe(
      "only a running plan can be paused",
    );
    expect((await run(plan.id, {}, r)).body.message).toBe(
      "choose confirm, continue, pause or cancel",
    );
    expect((await run("plan_none", { pause: {} }, r)).body.message).toBe(
      "plan not found",
    );
    // A draft running on the ontology keeps it proposed.
    Object.assign(config, { ontologyStepMs: 60_000 });
    expect(
      (
        await call("POST", `${F}:generate`, {
          connectorIds: ["conn_acme_stripe"],
        })
      ).status,
    ).toBe(200);
    expect((await run(plan.id, { confirm: {} }, r)).body).toMatchObject({
      code: 9,
      message:
        "a draft is running on this ontology: wait for it to end or cancel it",
    });
    expect((await get(plan.id)).state).toBe("proposed");
  });

  it("passes over a newer draft that stopped early", async () => {
    // None finished: the agent still proposes a plan, from the sources.
    const stopEarly = async () => {
      Object.assign(config, { ontologyStepMs: 0, ontologyStopsEarly: true });
      const g = (
        await call("POST", `${F}:generate`, {
          connectorIds: ["conn_acme_stripe"],
        })
      ).body.generation as wfe.OntologyGeneration;
      await generation(F, g.id);
      Object.assign(config, { ontologyStopsEarly: false });
      const v = await newest();
      expect(ontologyVersion(FRESH, v.id)!.definition.status).toBe(
        "budget_exhausted",
      );
      return v;
    };
    const stopped = await stopEarly();
    expect((await call("POST", `${F}/plans`, { plan: TWO })).body.message).toBe(
      "this ontology has no finished version yet: have the agent propose a plan, or draft it whole",
    );
    // Tables whose drafts leave no question open, so every step finishes.
    const first = await proposed(
      {},
      {
        goal: TWO.goal,
        entries: [
          { ...TWO.entries[0]!, sources: [stripe("customers")] },
          {
            name: "promos",
            description: "Coupons.",
            sources: [stripe("coupons")],
            mode: "draft",
          },
        ],
      },
    );
    expect(first.baseVersionId).toBe("");
    const confirm = (p: wfe.OntologyPlan) =>
      run(p.id, { confirm: { reviewAfterFirst: false } }, p.revision!);
    expect((await confirm(first)).status).toBe(200);
    expect((await get(first.id)).state).toBe("done");
    const split = await newest();
    expect(split.version).toBeGreaterThan(stopped.version!);

    // A whole draft that stops early leaves the split one the plans' base.
    expect((await stopEarly()).version).toBeGreaterThan(split.version!);
    expect(
      (await call("POST", `${F}/plans:propose`, { goal: "More." })).body
        .details[0].reason,
    ).toBe("FOUNDRY_SUBGRAPH_BASE_SPLIT" satisfies wfe.OntologyPlanReason);
    const add = await call("POST", `${F}/plans`, {
      plan: {
        goal: "Codes.",
        entries: [
          {
            name: "codes",
            description: "Promotion codes.",
            uses: ["core", "promos"],
            sources: [stripe("promotion_codes")],
            mode: "draft",
          },
        ],
      },
    } satisfies wfe.CreateOntologyPlanRequest);
    expect(add.body.plan.baseVersionId).toBe(split.id);
    expect((await confirm(add.body.plan)).status).toBe(200);
    expect((await get(add.body.plan.id)).state).toBe("done");
    expect((await newest()).subgraphs!.map((g) => g.name).sort()).toEqual([
      "codes",
      "core",
      "promos",
    ]);
  });

  it("refuses a confirm once a finished version newer than its base exists", async () => {
    const plan = await proposed();
    const g = (
      await call("POST", `${F}:generate`, {
        connectorIds: ["conn_acme_stripe"],
      })
    ).body.generation as wfe.OntologyGeneration;
    await generation(F, g.id);
    expect(
      (await run(plan.id, { confirm: {} }, plan.revision!)).body.message,
    ).toBe(
      "this plan isn't over the newest finished version: start a new plan on that one",
    );
  });

  it("pauses after its live step, and continues", async () => {
    const plan = await proposed({ ontologyStepMs: 60_000 });
    const running = (
      await run(
        plan.id,
        { confirm: { reviewAfterFirst: false } },
        plan.revision!,
      )
    ).body.plan as wfe.OntologyPlan;
    const pausing = (await run(plan.id, { pause: {} }, running.revision!)).body
      .plan as wfe.OntologyPlan;
    expect(pausing).toMatchObject({ state: "running", pauseRequested: true });
    expect(pausing.steps![0]!.status).toBe("ONTOLOGY_GENERATION_STATUS_QUEUED");
    const spy = vi.spyOn(Date, "now").mockReturnValue(Date.now() + 130_000);
    try {
      const paused = await get(plan.id);
      expect(paused).toMatchObject({
        state: "holding",
        holdReason: "paused",
        holdEntry: 1,
      });
      Object.assign(config, { ontologyStepMs: 0 });
      const resumed = (await run(plan.id, { continue: {} }, paused.revision!))
        .body.plan as wfe.OntologyPlan;
      expect(resumed.pauseRequested).toBe(false);
      expect((await get(plan.id)).state).toBe("done");
    } finally {
      spy.mockRestore();
    }
  });

  it("holds at its ceiling until it is raised above what it spent", async () => {
    const plan = await proposed();
    await run(
      plan.id,
      { confirm: { reviewAfterFirst: false, maxUsdMicros: "100000" } },
      plan.revision!,
    );
    const held = await get(plan.id);
    expect(held).toMatchObject({
      state: "holding",
      holdReason: "ceiling",
      holdEntry: 1,
      spentUsdMicros: "250000",
    });
    // Until the AI a plan includes decides, an amount is asked for.
    Object.assign(config, { aiAllowanceDecides: false });
    expect(
      (await run(plan.id, { continue: {} }, held.revision!)).body.message,
    ).toBe("raise max_usd_micros above what the plan has spent to continue");
    expect(
      (
        await run(
          plan.id,
          { continue: { maxUsdMicros: "250000" } },
          held.revision!,
        )
      ).body.message,
    ).toBe("max_usd_micros must exceed what the plan has spent");
    expect(
      (
        await run(
          plan.id,
          { continue: { exports: "ONTOLOGY_PLAN_EXPORTS_SKIP" } },
          held.revision!,
        )
      ).body.message,
    ).toBe("exports is for a plan that holds for what its step wanted");
    const raised = await run(
      plan.id,
      { continue: { maxUsdMicros: "900000" } },
      held.revision!,
    );
    expect(raised.body.plan.maxUsdMicros).toBe("900000");
    expect((await get(plan.id)).state).toBe("done");
  });

  it("holds on a failed step with its error, and drafts the entry again on continue", async () => {
    const plan = await proposed({ ontologyOutcome: "fail" });
    await run(plan.id, { confirm: {} }, plan.revision!);
    const held = await get(plan.id);
    expect(held).toMatchObject({
      state: "holding",
      holdReason: "failed",
      holdEntry: 0,
    });
    expect(held.holdDetail).toBe(held.steps![0]!.error);
    Object.assign(config, { ontologyOutcome: "succeed" });
    const retried = (await run(plan.id, { continue: {} }, held.revision!)).body
      .plan as wfe.OntologyPlan;
    expect(retried.steps!.map((s) => s.entry)).toEqual([0, 0]);
    expect((await get(plan.id)).holdReason).toBe("review");
  });

  it("holds when its driver can no longer manage it, and an owner or admin's continue takes it over", async () => {
    const plan = await proposed({ alanRole: "WORKSPACE_ROLE_ADMIN" });
    await run(plan.id, { confirm: {} }, plan.revision!, "usr_alan");
    const review = await get(plan.id);
    expect(review.driverUserId).toBe("usr_alan");
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_MEMBER" });
    // Alan's own continue is a member's: refused.
    expect(
      (await run(plan.id, { continue: {} }, review.revision!, "usr_alan"))
        .status,
    ).toBe(403);
    // Ada's continue takes it over before the next step is queued.
    const taken = (await run(plan.id, { continue: {} }, review.revision!)).body
      .plan as wfe.OntologyPlan;
    expect(taken.driverUserId).toBe("usr_ada");
    expect((await get(plan.id)).state).toBe("done");
  });

  it("holds for its driver gone at the next step it queues", async () => {
    const plan = await proposed({
      alanRole: "WORKSPACE_ROLE_ADMIN",
      ontologyStepMs: 60_000,
    });
    await run(
      plan.id,
      { confirm: { reviewAfterFirst: false } },
      plan.revision!,
      "usr_alan",
    );
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_MEMBER" });
    const spy = vi.spyOn(Date, "now").mockReturnValue(Date.now() + 130_000);
    try {
      const gone = await get(plan.id);
      expect(gone).toMatchObject({
        state: "holding",
        holdReason: "driver_gone",
        holdEntry: 1,
      });
      expect(
        (await run(plan.id, { continue: {} }, gone.revision!)).body.plan
          .driverUserId,
      ).toBe("usr_ada");
    } finally {
      spy.mockRestore();
    }
  });

  it("cancels its live step with it, and keeps the versions its steps made", async () => {
    const plan = await proposed({ ontologyStepMs: 60_000 });
    const running = (await run(plan.id, { confirm: {} }, plan.revision!)).body
      .plan as wfe.OntologyPlan;
    const cancelled = (await run(plan.id, { cancel: {} }, running.revision!))
      .body.plan as wfe.OntologyPlan;
    expect(cancelled.state).toBe("cancelled");
    expect(cancelled.steps![0]!.status).toBe(
      "ONTOLOGY_GENERATION_STATUS_CANCELLED",
    );
    expect((await ontology(FRESH)).livePlan).toBeUndefined();
    expect(
      (await run(plan.id, { cancel: {} }, cancelled.revision!)).body.message,
    ).toBe("this plan already ended");
  });

  it("expires a holding plan after 14 days", async () => {
    const plan = await proposed();
    await run(plan.id, { confirm: {} }, plan.revision!);
    const held = await get(plan.id);
    const spy = vi
      .spyOn(Date, "now")
      .mockReturnValue(Date.parse(held.expiresAt!) + 1);
    try {
      expect((await get(plan.id)).state).toBe("expired");
      expect((await ontology(FRESH)).livePlan).toBeUndefined();
    } finally {
      spy.mockRestore();
    }
  });

  it("adds a subgraph to a split version, and redrafts one over it", async () => {
    seedSubgraphFixture();
    const created = (
      await call("POST", `${A}/plans`, {
        plan: {
          goal: "Refunds.",
          entries: [
            {
              name: "refunds",
              description: "Refunds of invoices.",
              uses: ["core"],
              sources: [stripe("refunds")],
              mode: "draft",
            },
          ],
        },
      })
    ).body.plan as wfe.OntologyPlan;
    await run(created.id, { confirm: {} }, created.revision!, undefined, A);
    const added = await get(created.id, A);
    expect(added.state).toBe("done");
    const version = await newest(A);
    expect(version.id).toBe(added.headVersionId);
    expect(version.subgraphs!.map((s) => s.name).sort()).toEqual([
      "billing",
      "core",
      "refunds",
    ]);
    // Done without loading: nothing was made current.
    expect((await ontology(AREAS_ONTOLOGY)).currentVersionId).not.toBe(
      version.id,
    );

    const redraft = (
      await call("POST", `${A}/plans`, {
        plan: {
          entries: [
            {
              name: "billing",
              description: "The invoices customers are billed.",
              uses: ["core"],
              sources: [stripe("invoices")],
              mode: "redraft",
            },
          ],
        },
      })
    ).body.plan as wfe.OntologyPlan;
    expect(redraft.baseVersionId).toBe(version.id);
    await run(redraft.id, { confirm: {} }, redraft.revision!, undefined, A);
    const redrafted = await get(redraft.id, A);
    expect(redrafted.state).toBe("done");
    const g = await generation(A, redrafted.steps![0]!.generationId);
    expect(g.title).toBe("Redraft billing");
    const after = await newest(A);
    expect(after.subgraphs!.map((s) => s.name).sort()).toEqual([
      "billing",
      "core",
      "refunds",
    ]);
    expect(after.id).not.toBe(version.id);
  });

  describe("with the plan's test knobs", () => {
    /** The plan holding for review after core, and the next step's knob set. */
    async function reviewed(knobs: Record<string, unknown>) {
      const plan = await proposed();
      await run(plan.id, { confirm: {} }, plan.revision!);
      const review = await get(plan.id);
      expect(review.holdReason).toBe("review");
      Object.assign(config, knobs);
      return review;
    }
    /** The plan after its first step, run with no review and `knobs` set while it ran. */
    async function afterFirst(knobs: Record<string, unknown>) {
      const plan = await proposed({ ontologyStepMs: 60_000 });
      await run(
        plan.id,
        { confirm: { reviewAfterFirst: false } },
        plan.revision!,
      );
      Object.assign(config, knobs);
      const spy = vi.spyOn(Date, "now").mockReturnValue(Date.now() + 130_000);
      try {
        return await get(plan.id);
      } finally {
        spy.mockRestore();
        // The steps a Continue queues from now end at once.
        Object.assign(config, { ontologyStepMs: 0 });
      }
    }
    const modes = (p: wfe.OntologyPlan) => p.steps!.map((s) => s.mode);

    it("paces a plan's generations by planStepMs, before ontologyStepMs", async () => {
      Object.assign(config, { ontologyStepMs: 0, planStepMs: 60_000 });
      const g = (await call("POST", `${F}/plans:propose`, { goal: TWO.goal }))
        .body.generation as wfe.OntologyGeneration;
      expect((await generation(F, g.id)).status).toBe(
        "ONTOLOGY_GENERATION_STATUS_QUEUED",
      );
      expect(
        (await call("POST", `${F}/generations/${g.id}:cancel`, {})).status,
      ).toBe(200);
      Object.assign(config, { planStepMs: 0 });
      const plan = await proposed({ planStepMs: 60_000 });
      const running = (await run(plan.id, { confirm: {} }, plan.revision!)).body
        .plan as wfe.OntologyPlan;
      expect(running.steps![0]!.status).toBe(
        "ONTOLOGY_GENERATION_STATUS_QUEUED",
      );
      const spy = vi.spyOn(Date, "now").mockReturnValue(Date.now() + 130_000);
      try {
        expect((await get(plan.id)).holdReason).toBe("review");
      } finally {
        spy.mockRestore();
      }
    });

    it("fails the next step only", async () => {
      const plan = await reviewed({ planOutcome: "fail" });
      await run(plan.id, { continue: {} }, plan.revision!);
      const failed = await get(plan.id);
      expect(failed).toMatchObject({ holdReason: "failed", holdEntry: 1 });
      expect(config).not.toHaveProperty("planOutcome");
      await run(plan.id, { continue: {} }, failed.revision!);
      expect((await get(plan.id)).state).toBe("done");
    });

    it("holds a step stopped at its cap, whose version isn't the head, and carries it on", async () => {
      const plan = await proposed({ planOutcome: "capped" });
      await run(plan.id, { confirm: {} }, plan.revision!);
      const capped = await get(plan.id);
      expect(capped).toMatchObject({
        state: "holding",
        holdReason: "capped",
        holdEntry: 0,
        // Its stopped version is skipped: the plan has no version yet.
        headVersionId: "",
      });
      expect(capped.steps![0]).toMatchObject({
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        finished: false,
      });
      expect(capped.steps![0]!.resultVersionId).toBeTruthy();
      const stopped = await generation(F, capped.steps![0]!.generationId);
      expect(stopped.continuable).toBe(true);
      expect(stopped.progress?.stopped).toBe("ONTOLOGY_GENERATION_STOP_STEPS");
      const version = (
        await call("GET", `${F}/versions/${capped.steps![0]!.resultVersionId}`)
      ).body.version as wfe.OntologyVersion;
      expect((version.definition as { status?: string }).status).toBe(
        "budget_exhausted",
      );
      expect(config).not.toHaveProperty("planOutcome");

      const carried = (await run(plan.id, { continue: {} }, capped.revision!))
        .body.plan as wfe.OntologyPlan;
      expect(modes(carried)).toEqual(["draft", "continue"]);
      const step = await generation(F, carried.steps![1]!.generationId);
      expect(step).toMatchObject({
        title: "Draft core",
        baseVersionId: "",
        planStep: { entry: 0, mode: "continue" },
      });
      const review = await get(plan.id);
      expect(review).toMatchObject({ holdReason: "review", holdEntry: 0 });
      expect(review.headVersionId).toBe(review.steps![1]!.resultVersionId);
    });

    it("leaves a step's stopped draft to its plan: Generate won't continue it", async () => {
      const plan = await proposed({ planOutcome: "capped" });
      await run(plan.id, { confirm: {} }, plan.revision!);
      const capped = await get(plan.id);
      await run(plan.id, { cancel: {} }, capped.revision!);
      const refused = await call("POST", `${F}:generate`, {
        continueGenerationId: capped.steps![0]!.generationId,
      });
      expect([refused.status, refused.body.message]).toEqual([
        400,
        "this draft was a step of a subgraph plan, which only its plan continues: start a new plan or generate again",
      ]);
    });

    it("holds for what a step wanted, applies it as an exports step, then redrafts the entry", async () => {
      const review = await reviewed({ planOutcome: "exports" });
      await run(review.id, { continue: {} }, review.revision!);
      const wants = await get(review.id);
      expect(wants).toMatchObject({
        state: "holding",
        holdReason: "exports_wanted",
        holdEntry: 1,
      });
      // What billing's cut added to core: the types it links to.
      const exported = wants.wanted!.exports!;
      expect(exported.length).toBeGreaterThan(0);
      expect(exported.every((e) => e.subgraph === "core")).toBe(true);
      expect(wants.wanted!.uses ?? []).toEqual([]);
      const head = (await call("GET", `${F}/versions/${wants.headVersionId}`))
        .body.version as wfe.OntologyVersion;
      expect(wants.headVersionId).toBe(wants.steps![1]!.resultVersionId);
      expect((await ontology(FRESH)).livePlan).toMatchObject({
        state: "holding",
        holdReason: "exports_wanted",
        entryName: "billing",
      });
      // A Continue says whether to add it.
      expect(
        (await run(review.id, { continue: {} }, wants.revision!)).body.message,
      ).toBe(
        "choose whether to add what this step wanted: exports APPLY or SKIP",
      );

      const applied = (
        await run(
          review.id,
          { continue: { exports: "ONTOLOGY_PLAN_EXPORTS_APPLY" } },
          wants.revision!,
        )
      ).body.plan as wfe.OntologyPlan;
      // At a pace of 0 the exports step and the redraft end in that read.
      expect(applied.state).toBe("done");
      const exportsStep = await generation(F, applied.steps![2]!.generationId);
      expect(exportsStep).toMatchObject({
        title: "Add exports to billing",
        baseVersionId: head.id,
        revision: { parentVersionId: head.id, dryRun: false, split: true },
        planStep: { entry: 1, mode: "exports", subgraph: "billing" },
      });
      const done = await get(review.id);
      expect(done.state).toBe("done");
      expect(modes(done)).toEqual(["draft", "draft", "exports", "redraft"]);
      const redraft = await generation(F, done.steps![3]!.generationId);
      expect(redraft).toMatchObject({
        title: "Redraft billing",
        baseVersionId: done.steps![2]!.resultVersionId,
      });
      // Every type wanted is core's export in the last version.
      const last = (await call("GET", `${F}/versions/${done.headVersionId}`))
        .body.version as wfe.OntologyVersion;
      const toml = String(
        (last.definition as { ontology_toml?: string }).ontology_toml,
      );
      for (const e of exported) expect(toml).toContain(`"${e.type}"`);
      expect(config).not.toHaveProperty("planOutcome");
    });

    it("retries a failed exports step as it was queued", async () => {
      const review = await reviewed({ planOutcome: "exports" });
      await run(review.id, { continue: {} }, review.revision!);
      const wants = await get(review.id);
      // Apply's revision fails, then is queued again with its partition.
      Object.assign(config, { ontologyOutcome: "fail" });
      await run(
        review.id,
        { continue: { exports: "ONTOLOGY_PLAN_EXPORTS_APPLY" } },
        wants.revision!,
      );
      const failed = await get(review.id);
      expect(failed).toMatchObject({ holdReason: "failed", holdEntry: 1 });
      Object.assign(config, { ontologyOutcome: "succeed" });
      await run(review.id, { continue: {} }, failed.revision!);
      const retried = await get(review.id);
      expect(modes(retried)).toEqual([
        "draft",
        "draft",
        "exports",
        "exports",
        "redraft",
      ]);
      expect(retried.state).toBe("done");
    });

    it("goes on without what a step wanted on Skip", async () => {
      const review = await reviewed({ planOutcome: "exports" });
      await run(review.id, { continue: {} }, review.revision!);
      const wants = await get(review.id);
      await run(
        review.id,
        { continue: { exports: "ONTOLOGY_PLAN_EXPORTS_SKIP" } },
        wants.revision!,
      );
      const done = await get(review.id);
      expect(done.state).toBe("done");
      expect(modes(done)).toEqual(["draft", "draft"]);
    });

    it("waits while a step asks its questions, and goes on once they are answered", async () => {
      const review = await reviewed({ planOutcome: "needs_input" });
      await run(review.id, { continue: {} }, review.revision!);
      const waiting = await get(review.id);
      expect(waiting.state).toBe("running");
      const step = waiting.steps![1]!;
      expect(step.status).toBe("ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT");
      expect(Date.parse(step.answersDueAt!)).toBeGreaterThan(Date.now());
      expect((await ontology(FRESH)).livePlan).toMatchObject({
        state: "running",
        entryName: "billing",
      });
      const answered = await call(
        "POST",
        `${F}/generations/${step.generationId}:answer`,
        { round: 1, useDefaults: true },
      );
      expect(answered.status).toBe(200);
      expect((await get(review.id)).state).toBe("done");
    });

    it("holds a step it can't build: refused, in the backend's words, until Continue builds it", async () => {
      const held = await afterFirst({ planOutcome: "refused" });
      expect(held).toMatchObject({
        state: "holding",
        holdReason: "refused",
        holdEntry: 1,
        holdDetail:
          "No AI provider is set up. An owner can choose one in Settings › AI models.",
      });
      expect(config).not.toHaveProperty("planOutcome");
      await run(held.id, { continue: {} }, held.revision!);
      expect((await get(held.id)).state).toBe("done");
    });

    it("refuses a step whose connection was deleted, naming it as the backend reads its row", async () => {
      const review = await reviewed({});
      expect(
        (await call("DELETE", `${W}/connectors/conn_acme_stripe`)).status,
      ).toBe(200);
      const refused = await run(review.id, { continue: {} }, review.revision!);
      expect([refused.status, refused.body.code, refused.body.message]).toEqual(
        [
          400,
          9,
          'billing read invoices from "Stripe", a connection that was deleted: give billing other sources',
        ],
      );
      expect((await get(review.id)).holdReason).toBe("review");
    });

    it("holds a head too large for one more step", async () => {
      const held = await afterFirst({ planOutcome: "too_large" });
      const head = (await call("GET", `${F}/versions/${held.headVersionId}`))
        .body.version as wfe.OntologyVersion;
      expect(held).toMatchObject({
        holdReason: "too_large",
        holdEntry: 1,
        holdDetail: `version ${head.version}'s items and files are 700 KiB, and a step drafts over at most 640 KiB: this ontology is too large to draft one more subgraph in a step`,
      });
    });

    it("refuses a confirm whose first step it can't build, leaving the plan proposed", async () => {
      const plan = await proposed({ planOutcome: "too_large" });
      const refused = await run(plan.id, { confirm: {} }, plan.revision!);
      expect([refused.status, refused.body.code, refused.body.message]).toEqual(
        [
          400,
          9,
          "this ontology is too large to draft one more subgraph in a step",
        ],
      );
      const still = await get(plan.id);
      expect(still).toMatchObject({
        state: "proposed",
        revision: plan.revision,
        driverUserId: "",
        steps: [],
      });
      expect(
        (await run(plan.id, { confirm: {} }, plan.revision!)).body.plan.state,
      ).toBe("running");
    });

    it("refuses a step whose own source is gone, in the backend's words", async () => {
      const plan = await proposed(
        {},
        {
          ...TWO,
          entries: [
            { ...TWO.entries[0]!, sources: [stripe("ghosts")] },
            TWO.entries[1]!,
          ],
        },
      );
      const refused = await run(plan.id, { confirm: {} }, plan.revision!);
      expect(refused.status).toBe(400);
      expect(refused.body.message).toMatch(
        /^"[^"]+" no longer syncs ghosts: sync it again, or give core other sources$/,
      );
      expect((await get(plan.id)).state).toBe("proposed");
    });

    it("holds for its driver gone under planDriverGone, once", async () => {
      const held = await afterFirst({ planDriverGone: true });
      expect(held).toMatchObject({
        holdReason: "driver_gone",
        holdEntry: 1,
        holdDetail:
          "the person driving this plan is no longer an owner or admin of the workspace: continue it to take it over",
      });
      expect(config).not.toHaveProperty("planDriverGone");
      await run(held.id, { continue: {} }, held.revision!);
      expect((await get(held.id)).state).toBe("done");
    });

    it("expires proposed and holding plans under planExpire", async () => {
      const plan = await proposed({ planExpire: true });
      expect((await get(plan.id)).state).toBe("expired");
      expect((await ontology(FRESH)).livePlan).toBeUndefined();
    });
  });
});

describe("verifying a subgraph", () => {
  beforeEach(() => {
    seedSubgraphFixture();
    Object.assign(config, { ontologyStepMs: 0 });
  });
  const version = async (path: string, id: string) =>
    (await call("GET", `${path}/versions/${id}`)).body
      .version as wfe.OntologyVersion;
  const verify = (path: string, id: string, name: string, body: unknown) =>
    call("POST", `${path}/versions/${id}/subgraphs/${name}:verify`, body);
  /** A version made by :revise with a partition, once it has ended. */
  async function split(parent: string, partition: wfe.OntologyPartition) {
    const g = (
      await call("POST", `${O}/versions/${parent}:revise`, { partition })
    ).body.generation as wfe.OntologyGeneration;
    const done = await generation(O, g.id);
    expect(done.status).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
    return done.resultVersionId!;
  }
  const review = (v: wfe.OntologyVersion, name: string) =>
    v.subgraphs!.find((s) => s.name === name)!.review;

  it("gives every subgraph of a split version its digest, and no review until one is verified", async () => {
    const v = await version(A, AREAS_SPLIT);
    expect(v.subgraphs!.map((s) => s.name).sort()).toEqual(["billing", "core"]);
    for (const s of v.subgraphs!) {
      expect(s.digest).toMatch(/^sha256:[0-9a-f]{64}$/);
      expect(s.review).toBeNull();
    }
    expect(new Set(v.subgraphs!.map((s) => s.digest)).size).toBe(2);
    expect((await version(A, AREAS_WHOLE)).subgraphs).toEqual([]);
  });

  it("verifies the digest the caller read, by the caller, now, and lists it so", async () => {
    const core = (await version(A, AREAS_SPLIT)).subgraphs!.find(
      (s) => s.name === "core",
    )!;
    const done = await verify(A, AREAS_SPLIT, "core", {
      digest: core.digest!,
    } satisfies wfe.VerifyOntologySubgraphRequest);
    expect(done.status).toBe(200);
    const subgraph = (done.body as wfe.OntologyVersionSubgraphResponse)
      .subgraph;
    expect(subgraph).toMatchObject({
      name: "core",
      digest: core.digest,
      review: {
        state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED",
        byName: "Ada Lovelace",
      },
    });
    expect(Date.parse(subgraph!.review!.at!)).not.toBeNaN();
    const listed = (await call("GET", `${A}/versions`)).body
      .versions as wfe.OntologyVersion[];
    const v = listed.find((x) => x.id === AREAS_SPLIT)!;
    expect(review(v, "core")).toEqual(subgraph!.review);
    expect(review(v, "billing")).toBeNull();
    // Verifying it again writes the review anew.
    expect(
      (await verify(A, AREAS_SPLIT, "core", { digest: core.digest })).status,
    ).toBe(200);
  });

  it("refuses a digest that isn't the subgraph's, or none", async () => {
    for (const body of [{ digest: "sha256:00" }, {}, undefined]) {
      const r = await verify(A, AREAS_SPLIT, "core", body);
      expect([r.status, r.body.code, r.body.message]).toEqual([
        400,
        9,
        "this subgraph isn't what you verified: reload the version and check it again",
      ]);
    }
    const unknown = await verify(A, AREAS_SPLIT, "shipping", {
      digest: "sha256:00",
    });
    expect([unknown.status, unknown.body.message]).toEqual([
      404,
      'this version has no subgraph called "shipping"',
    ]);
    expect(review(await version(A, AREAS_SPLIT), "core")).toBeNull();
  });

  it("asks for a new version when a subgraph was stored without a digest", async () => {
    ontologyVersion(AREAS_ONTOLOGY, AREAS_SPLIT)!.subgraphs.find(
      (s) => s.name === "core",
    )!.digest = "";
    const r = await verify(A, AREAS_SPLIT, "core", { digest: "" });
    expect([r.status, r.body.message]).toEqual([
      400,
      "Create a new version to verify its subgraphs",
    ]);
  });

  it("is an owner's or admin's", async () => {
    const { digest } = (await version(A, AREAS_SPLIT)).subgraphs![0]!;
    const name = (await version(A, AREAS_SPLIT)).subgraphs![0]!.name;
    const r = await call(
      "POST",
      `${A}/versions/${AREAS_SPLIT}/subgraphs/${name}:verify`,
      { digest },
      "usr_alan",
    );
    expect(r.status).toBe(403);
  });

  it("keeps a verification through a rename and across versions, and says when a subgraph changed since", async () => {
    const first = await split("ver_seed_3", CONTRACTS_SPLIT);
    const v1 = await version(O, first);
    const core = v1.subgraphs!.find((s) => s.name === "core")!;
    expect(
      (await verify(O, first, "core", { digest: core.digest })).status,
    ).toBe(200);
    // The same items under another name: the same digest, still verified.
    const renamed = await split(first, {
      subgraphs: {
        shared: CONTRACTS_SPLIT.subgraphs.core!,
        billing: { ...CONTRACTS_SPLIT.subgraphs.billing!, uses: ["shared"] },
      },
      homes: {
        types: { Contract: "shared", Customer: "shared", Invoice: "billing" },
      },
    });
    const v2 = await version(O, renamed);
    expect(v2.subgraphs!.find((s) => s.name === "shared")!.digest).toBe(
      core.digest,
    );
    expect(review(v2, "shared")?.state).toBe(
      "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED",
    );
    // core described anew: changed since its newest review of that name.
    const edited = await split(first, {
      ...CONTRACTS_SPLIT,
      subgraphs: {
        ...CONTRACTS_SPLIT.subgraphs,
        core: {
          ...CONTRACTS_SPLIT.subgraphs.core!,
          description: "Customers and every contract with them.",
        },
      },
    });
    const v3 = await version(O, edited);
    expect(v3.subgraphs!.find((s) => s.name === "core")!.digest).not.toBe(
      core.digest,
    );
    expect(review(v3, "core")).toMatchObject({
      state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED",
      byName: "Ada Lovelace",
    });
    expect(review(v3, "billing")).toBeNull();
    // The version that was verified still is.
    expect(review(await version(O, first), "core")?.state).toBe(
      "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED",
    );
  });

  it("lists no digest or review while the deployment doesn't split", async () => {
    const { digest } = (await version(A, AREAS_SPLIT)).subgraphs!.find(
      (s) => s.name === "core",
    )!;
    await verify(A, AREAS_SPLIT, "core", { digest });
    Object.assign(config, { subgraphSplit: false });
    for (const s of (await version(A, AREAS_SPLIT)).subgraphs!)
      expect([s.digest, s.review]).toEqual(["", null]);
  });
});

describe("proposing a split of a version", () => {
  beforeEach(() => Object.assign(config, { ontologyStepMs: 0 }));
  const propose = (versionId: string, user?: string) =>
    call("POST", `${O}/versions/${versionId}/subgraphs:propose`, {}, user);

  it("queues a planning generation whose success is the agent's partition, which Revise takes", async () => {
    const queued = await propose("ver_seed_3");
    expect(queued.status).toBe(200);
    const g = queued.body.generation as wfe.OntologyGeneration;
    expect(g).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      title: "Propose subgraphs",
      propose: { kind: "split", proposedPlanId: "", versionId: "ver_seed_3" },
    });
    expect(g.tables!.length).toBeGreaterThan(0);
    const done = await generation(O, g.id);
    expect(done.status).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
    expect(done.resultVersionId).toBe("");
    const proposal = JSON.parse(done.proposal!) as wfe.AgentPlanResult;
    expect(contractErrors("plan_result", proposal)).toEqual([]);
    expect(proposal.status).toBe("done");
    const partition = (proposal as { partition: wfe.OntologyPartition })
      .partition;
    expect(Object.keys(partition.homes.types).sort()).toEqual([
      "Contract",
      "Customer",
      "Invoice",
    ]);
    // Every type comes from Stripe's tables, or (the contract) is written
    // by the route that fills the customer: one subgraph holds them all.
    expect(new Set(Object.values(partition.homes.types))).toEqual(
      new Set(Object.keys(partition.subgraphs)),
    );
    // No version: it drafts nothing, and lists leave its proposal out.
    expect(
      ((await call("GET", `${O}/versions`)).body.versions as unknown[]).length,
    ).toBe(3);
    const listed = (await call("GET", `${O}/generations`)).body
      .generations as wfe.OntologyGeneration[];
    expect(listed[0]!.proposal).toBeUndefined();
    // Revise takes it as it is.
    const revised = (
      await call("POST", `${O}/versions/ver_seed_3:revise`, {
        partition,
        dryRun: true,
      })
    ).body.generation as wfe.OntologyGeneration;
    expect((await generation(O, revised.id)).status).toBe(
      "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
    );
  });

  it("keeps the engine's failed result when the agent fails", async () => {
    Object.assign(config, { ontologyOutcome: "fail" });
    const g = (await propose("ver_seed_3")).body
      .generation as wfe.OntologyGeneration;
    const failed = await generation(O, g.id);
    expect(failed.status).toBe("ONTOLOGY_GENERATION_STATUS_FAILED");
    const proposal = JSON.parse(failed.proposal!);
    expect(contractErrors("plan_result", proposal)).toEqual([]);
    expect(proposal).toMatchObject({ status: "failed", error: failed.error });
  });

  it("fails when the version is deleted before the agent ends", async () => {
    Object.assign(config, { ontologyStepMs: 60_000 });
    const g = (await propose("ver_seed_3")).body
      .generation as wfe.OntologyGeneration;
    const v = ontologyVersion("ont_acme_contracts", "ver_seed_3")!;
    v.id = "ver_gone";
    vi.useFakeTimers({ toFake: ["Date"], now: Date.now() + 10 * 60_000 });
    try {
      const failed = await generation(O, g.id);
      expect([failed.status, failed.error]).toEqual([
        "ONTOLOGY_GENERATION_STATUS_FAILED",
        "the version to split was deleted",
      ]);
      expect(
        contractErrors("plan_result", JSON.parse(failed.proposal!)),
      ).toEqual([]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("is refused for a version Revise can't take, and while the ontology has a live generation", async () => {
    const v1 = await propose("ver_seed_1");
    expect([v1.status, v1.body.message]).toEqual([
      400,
      "only an agent version with generation inputs can be revised",
    ]);
    Object.assign(config, { ontologyStepMs: 60_000 });
    expect((await propose("ver_seed_3")).status).toBe(200);
    const again = await propose("ver_seed_3");
    expect([again.status, again.body.code]).toEqual([409, 6]);
    expect((await propose("ver_seed_3", "usr_alan")).status).toBe(403);
  });

  it("is refused while a plan of the ontology runs", async () => {
    seedSubgraphFixture();
    const created = await call("POST", `${A}/plans`, {
      plan: {
        goal: "Refunds.",
        entries: [
          {
            name: "refunds",
            description: "Refunds of invoices.",
            uses: ["core"],
            sources: [
              { table: { connectorId: "conn_acme_stripe", table: "refunds" } },
            ],
            mode: "draft",
          },
        ],
      },
    } satisfies wfe.CreateOntologyPlanRequest);
    expect(created.status).toBe(200);
    const plan = created.body.plan as wfe.OntologyPlan;
    Object.assign(config, { ontologyStepMs: 60_000 });
    const confirmed = await call("POST", `${A}/plans/${plan.id}:run`, {
      revision: plan.revision!,
      confirm: {},
    } satisfies wfe.RunOntologyPlanRequest);
    expect(confirmed.status).toBe(200);
    const live = await call(
      "POST",
      `${A}/versions/${AREAS_SPLIT}/subgraphs:propose`,
      {},
    );
    expect(live.body.details?.[0]?.reason).toBe(
      "FOUNDRY_SUBGRAPH_PLAN_LIVE" satisfies wfe.OntologyPlanReason,
    );
    // Every other writer of the ontology waits for the plan too: Generate
    // (a continue as well) and Revise, before the live step's 409.
    const others = await Promise.all([
      call("POST", `${A}:generate`, { goal: "More.", noConnectors: true }),
      call("POST", `${A}:generate`, { continueGenerationId: "gen_any" }),
      call("POST", `${A}/versions/${AREAS_SPLIT}:revise`, {
        edits: [{ remove: { itemId: "types.Refund" } }],
        dryRun: true,
      }),
    ]);
    for (const r of others)
      expect([r.status, r.body.details?.[0]?.reason]).toEqual([
        400,
        "FOUNDRY_SUBGRAPH_PLAN_LIVE",
      ]);
    // Once it is cancelled, they are the WFE's usual answers again.
    const read = (await call("GET", `${A}/plans/${plan.id}`)).body
      .plan as wfe.OntologyPlan;
    expect(
      (
        await call("POST", `${A}/plans/${plan.id}:run`, {
          revision: read.revision!,
          cancel: {},
        } satisfies wfe.RunOntologyPlanRequest)
      ).status,
    ).toBe(200);
    const after = await call("POST", `${A}/versions/${AREAS_SPLIT}:revise`, {
      edits: [{ remove: { itemId: "types.Refund" } }],
      dryRun: true,
    });
    expect(after.body.details?.[0]?.reason).not.toBe(
      "FOUNDRY_SUBGRAPH_PLAN_LIVE",
    );
  });
});

describe("the mock agent's split of a version", () => {
  const ONTOLOGY = `version = "draft"

[types.Account]
description = "An account."
props = { account_id = "string" }
key = ["account_id"]

[types.Invoice]
description = "An invoice."
props = { invoice_id = "string" }
key = ["invoice_id"]

[types.Event]
description = "Something an account did."
props = { event_id = "string" }
key = ["event_id"]

[types.Note]
description = "A note on an account."
props = { said = "string" }

[types.Promise]
description = "Something promised in a note."
props = { what = "string" }

[types.Orphan]
description = "Nothing fills it."
props = { x = "string" }

[links.billed]
from = "Invoice"
to = "Account"
description = "The invoice bills the account."
cardinality = "one"

[links.did]
from = "Event"
to = "Account"
description = "The account did it."
cardinality = "one"
`;
  const MAPPINGS = `version = "draft"
ontology = "draft"

[mappings.accounts]
source = "src_crm"

[mappings.accounts.bind.account]
type = "Account"
key = { account_id = "account_id" }
missing = "create"

[mappings.invoices]
source = "src_billing"
links = [{ link = "billed", from = "invoice", to = "account" }]

[mappings.invoices.bind.account]
type = "Account"
key = { account_id = "account_id" }
missing = "report"

[mappings.invoices.bind.invoice]
type = "Invoice"
key = { invoice_id = "invoice_id" }
missing = "create"

[mappings.events]
source = "src_events"
links = [{ link = "did", from = "event", to = "account" }]

[mappings.events.bind.account]
type = "Account"
key = { account_id = "account_id" }
missing = "report"

[mappings.events.bind.event]
type = "Event"
key = { event_id = "event_id" }
missing = "create"

[extractions.notes]
documents = "all"

[extractions.notes.types.Note]
create = true
props = ["said"]

[extractions.notes.types.Promise]
create = true
props = ["what"]
`;
  const bundle = (ontology = ONTOLOGY, mappings = MAPPINGS) =>
    readAgentBundle({ ontology_toml: ontology, mappings_toml: mappings });
  const GROUPS: Record<string, string> = {
    src_crm: "CRM",
    src_billing: "Billing",
    src_events: "Product events",
  };

  it("groups types by their sources, puts what several groups link to in core, and adds the exports and uses that needs", () => {
    const r = proposeSplit(bundle(), (id) => GROUPS[id]);
    expect(contractErrors("plan_result", r)).toEqual([]);
    if (r.status !== "done") throw new Error(r.error);
    // core first, then in the order of the types (by name) that start them.
    expect(Object.keys(r.partition.subgraphs)).toEqual([
      "core",
      "product_events",
      "billing",
      "documents",
    ]);
    expect(r.partition.homes.types).toEqual({
      Account: "core",
      Invoice: "billing",
      Event: "product_events",
      Note: "documents",
      Promise: "documents",
      Orphan: "core",
    });
    expect(r.partition.subgraphs.core!.exports).toContain("Account");
    expect(r.partition.subgraphs.billing!.uses).toEqual(["core"]);
    expect(r.findings).toEqual([]);
  });

  it("keeps what one route writes in one subgraph, with the group of a type a table creates", () => {
    const fills =
      MAPPINGS + "\n[extractions.notes.types.Account]\nprops = []\n";
    const r = proposeSplit(bundle(ONTOLOGY, fills), (id) => GROUPS[id]);
    if (r.status !== "done") throw new Error(r.error);
    const homes = r.partition.homes.types;
    expect(new Set([homes.Note, homes.Promise, homes.Account]).size).toBe(1);
  });

  it("merges groups past 16 into the last kept, saying so", () => {
    const many = Array.from({ length: 18 }, (_, i) => `T${i}`);
    const ontology = many
      .map(
        (t) =>
          `[types.${t}]\ndescription = "${t}."\nprops = { id = "string" }\nkey = ["id"]\n`,
      )
      .join("\n");
    const mappings = many
      .map(
        (t) =>
          `[mappings.m${t}]\nsource = "src_${t}"\n\n[mappings.m${t}.bind.x]\ntype = "${t}"\nkey = { id = "id" }\nmissing = "create"\n`,
      )
      .join("\n");
    const r = proposeSplit(
      bundle(`version = "draft"\n\n${ontology}`, mappings),
      (id) => `group ${id.slice(4)}`,
    );
    expect(contractErrors("plan_result", r)).toEqual([]);
    if (r.status !== "done") throw new Error(r.error);
    expect(Object.keys(r.partition.subgraphs)).toHaveLength(16);
    expect(r.findings.map((f) => f.kind)).toEqual([
      "too_many_subgraphs",
      "too_many_subgraphs",
    ]);
  });

  it("fails a version without types", () => {
    expect(proposeSplit(bundle("", ""), () => undefined)).toMatchObject({
      status: "failed",
      error: "this version has no types to group into subgraphs",
    });
  });
});
