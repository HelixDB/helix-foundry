import { beforeEach, describe, expect, it, vi } from "vitest";
import { contractErrors } from "../../mock/agent-contract";
import {
  AREAS_ONTOLOGY,
  AREAS_SPLIT,
  seedSubgraphFixture,
} from "../../mock/fixtures/subgraphs";
import { routes } from "../../mock/routes";
import { seedOntology } from "../../mock/routes/ontologies";
import { proposePlan, type PlanSource } from "../../mock/routes/ontology-agent";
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

  it("are refused with FOUNDRY_SUBGRAPH_SPLIT_OFF while the deployment doesn't split", async () => {
    Object.assign(config, { subgraphSplit: false });
    for (const [method, path, body] of [
      ...reads,
      ...writes,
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
      `${O}/versions/ver_seed_3/subgraphs:propose`,
      `${O}/versions/ver_seed_3/subgraphs/core:verify`,
    ])
      expect((await call("POST", path, {})).status, path).toBe(501);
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

  it("refuses a plan the checks refuse, a missing plan, and an ontology without a split newest version", async () => {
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
      message: expect.stringContaining("no version yet"),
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
      reason: "sales, support and staffing",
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
