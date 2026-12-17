import { beforeEach, describe, expect, it } from "vitest";
import { routes } from "../../mock/routes";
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

  it("find no plan to read or change, since the mock stores none yet", async () => {
    for (const [method, path, body] of [...reads, ...writes].filter(([, p]) =>
      p.includes("/plans/pln_1"),
    ))
      expect(
        (await call(method, path, body)).body.message,
        `${method} ${path}`,
      ).toBe("plan not found");
    for (const [method, path, body] of writes.filter(
      ([, p]) => !p.includes("/plans/pln_1"),
    ))
      expect((await call(method, path, body)).status, `${method} ${path}`).toBe(
        501,
      );
  });
});

describe("the plan advice", () => {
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
