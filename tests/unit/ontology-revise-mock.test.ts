import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as toml from "smol-toml";
import acme from "../../backend/onboarding/sample/acme.json";
import fixture from "../../mock/fixtures/agent-bundle-contracts.json";
import { CONTRACTS_SPLIT } from "../../mock/fixtures/subgraphs";
import { db, resetState, config } from "../../mock/state";
import { routes } from "../../mock/routes";
import {
  compileTemplate,
  matchTemplate,
  type HttpMethod,
} from "@/shared/route-template";
import {
  comparableSchema,
  reviseDefinition,
  splitDefinition,
} from "../../mock/routes/ontology-revise";
import {
  editItems,
  identifierEdit,
  readRevisionResult,
  removeMapping,
} from "@/web/areas/ontology/edit-model";
import { readAgentBundle } from "@/web/areas/ontology/model";
import { renderSubgraph } from "@/web/areas/ontology/subgraphs";
import { salesGraphBundle } from "../../mock/fixtures/sales-graph";
import { sourceId } from "../../mock/routes/ontology-agent";
import type * as wfe from "@/shared/wfe";
const O = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts";
const bundle = readAgentBundle(fixture);
const constraintToml =
  '[constraints.large]\ndescription = "Large invoices need approval."\nseverity = "warn"\ndatalog = \'violation(i) :- Invoice(i), i.amount_due > 1000000.\'';
/** constraint.large, put with this TOML. */
const large = (toml: string): wfe.OntologyEdit => ({
  put: { itemId: "constraint.large", toml },
});
const constraint = large(constraintToml);
const routeDoc = toml.parse(editItems(bundle)["extraction.contracts"]!) as any;
routeDoc.extractions.contracts.documents = "all";
const routeToml = toml.stringify(routeDoc);
const route: wfe.OntologyEdit = {
  put: { itemId: "extraction.contracts", toml: routeToml },
};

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
  throw new Error(`Missing mock route: ${path}`);
}
async function revise(
  edits: wfe.OntologyEdit[] = [route],
  dryRun = true,
  outcome = "succeed",
) {
  Object.assign(config, { ontologyStepMs: 10, ontologyOutcome: outcome });
  const created = await call("POST", `${O}/versions/ver_seed_3:revise`, {
    edits,
    dryRun,
  });
  expect(created.status).toBe(200);
  vi.setSystemTime(Date.now() + 100);
  return (await call("GET", `${O}/generations/${created.body.generation.id}`))
    .body.generation as wfe.OntologyGeneration;
}
async function load() {
  Object.assign(config, { loadStepMs: 10 });
  await call("POST", `${O}:set-current`, {
    versionId: "ver_seed_3",
    expectedCurrentVersionId: "ver_seed_1",
  });
  const created = await call("POST", `${O}/loads`, {
    versionId: "ver_seed_3",
    clientToken: "l",
  });
  expect(created.status).toBe(200);
  for (let n = 0; n < 6; n++) {
    vi.setSystemTime(Date.now() + 1000);
    await call("GET", `${O}/loads`);
  }
}
beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-19T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("Revise contract mock", () => {
  it("stores a dry-run result without a new version or changing current", async () => {
    const g = await revise();
    expect(g).toMatchObject({
      baseVersionId: "",
      revision: {
        parentVersionId: "ver_seed_3",
        dryRun: true,
        resultJson: JSON.stringify({
          status: "revised",
          findings: [],
          cards: [],
          rules: { count: 5, evaluated: 5 },
        }),
      },
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      resultVersionId: "",
    });
    // Lists leave the result out: only a read of the generation has it.
    expect(
      (await call("GET", `${O}/generations`)).body.generations[0],
    ).toMatchObject({
      id: g.id,
      revision: { parentVersionId: "ver_seed_3", dryRun: true },
    });
    expect(
      (await call("GET", `${O}/generations`)).body.generations[0].revision,
    ).not.toHaveProperty("resultJson");
    expect(readRevisionResult(g.revision?.resultJson)).not.toHaveProperty(
      "definition",
    );
    expect((await call("GET", `${O}/versions`)).body.versions).toHaveLength(3);
    expect((await call("GET", O)).body.ontology.currentVersionId).toBe(
      "ver_seed_1",
    );
  });
  it("creates an immutable derived version, retains tables, rules/cards and leaves pointers unchanged", async () => {
    await load();
    const before = (await call("GET", `${O}/versions/ver_seed_3`)).body.version;
    const preview = await revise([route, constraint]);
    // A comparable load, of which the mock reads no entity.
    expect(readRevisionResult(preview.revision?.resultJson)).toMatchObject({
      status: "revised",
      findings: [],
      cards: [
        {
          item: "constraint.large",
          verdict: "warn",
          card: { unmeasured: "entities" },
        },
      ],
    });
    expect(preview.resultVersionId).toBe("");
    const g = await revise([route, constraint], false);
    expect(g.tables).toEqual([
      { connectorId: "conn_acme_stripe", table: "customers" },
      { connectorId: "conn_acme_stripe", table: "invoices" },
    ]);
    // It reads its parent version's scope, not the sets its parent's
    // generation picked (one of them deleted since).
    expect(g.documentSetIds).toEqual(["set_acme_general"]);
    const next = (await call("GET", `${O}/versions/${g.resultVersionId}`)).body
      .version;
    expect(next).toMatchObject({
      version: 4,
      generationId: g.id,
      source: "ONTOLOGY_SOURCE_MANUAL",
      definition: { parent_version_id: "ver_seed_3" },
      isCurrent: false,
    });
    expect(next.documentSetIds).toEqual(["set_acme_general"]);
    expect(next.definition.ontology_toml).toContain("[constraints.large]");
    expect(toml.parse(next.definition.mappings_toml).extractions).toMatchObject(
      { contracts: { documents: "all" } },
    );
    expect(
      readAgentBundle(next.definition).items["constraint.large"],
    ).toMatchObject({
      verdict: "warn",
      card: { unmeasured: "entities", instances: 0 },
      status: "user_edited",
    });
    expect(
      (await call("GET", `${O}/versions/ver_seed_3`)).body.version,
    ).toEqual(before);
    expect((await call("GET", O)).body.ontology.currentVersionId).toBe(
      "ver_seed_3",
    );
    expect((await call("GET", `${O}/versions`)).body.versions).toHaveLength(4);
    expect(next.definition.rules).toEqual({ count: 6, evaluated: 6 });
    expect(readRevisionResult(g.revision?.resultJson)?.rules).toEqual({
      count: 6,
      evaluated: 6,
    });
    const loaded = await call("POST", `${O}/loads`, {
      versionId: next.id,
      clientToken: "unevaluated",
    });
    expect(loaded.status).toBe(200);
  });
  it("withholds what Revise measured on the load from one who can't query its database", async () => {
    const g = await revise([constraint], false);
    const own = await call("GET", `${O}/versions/${g.resultVersionId}`);
    expect(own.body.version).not.toHaveProperty("evidenceWithheld");
    Object.assign(config, { ontologyDatabaseHidden: true });
    const read = (await call("GET", `${O}/generations/${g.id}`)).body
      .generation as wfe.OntologyGeneration;
    expect(read.revision).toEqual({
      parentVersionId: "ver_seed_3",
      dryRun: false,
      // By edits, not a partition.
      split: false,
      resultWithheld: true,
    });
    // A revised version's items go without their cards, and say so.
    const hidden = (await call("GET", `${O}/versions/${g.resultVersionId}`))
      .body.version as wfe.OntologyVersion;
    expect(hidden.evidenceWithheld).toBe(true);
    const items = readAgentBundle(hidden.definition).items;
    expect(Object.values(items).some((i) => "card" in i)).toBe(false);
    expect(items["constraint.large"]).toMatchObject({ verdict: "warn" });
    expect(
      (
        await call("POST", `${O}:set-current`, {
          versionId: g.resultVersionId,
          expectedCurrentVersionId: "ver_seed_1",
        })
      ).body.version,
    ).toMatchObject({ evidenceWithheld: true, isCurrent: true });
    // A generated draft's cards measure no load: they stay.
    const seeded = (await call("GET", `${O}/versions/ver_seed_3`)).body
      .version as wfe.OntologyVersion;
    expect(seeded).not.toHaveProperty("evidenceWithheld");
    expect(
      Object.values(readAgentBundle(seeded.definition).items).some(
        (i) => i.card != null,
      ),
    ).toBe(true);
    // The stored version keeps them.
    Object.assign(config, { ontologyDatabaseHidden: false });
    expect(
      (await call("GET", `${O}/versions/${g.resultVersionId}`)).body.version
        .definition,
    ).toEqual(own.body.version.definition);
  });
  it("caps constraints without a comparable load at warn and counts them as evaluated", async () => {
    const g = await revise([constraint], false);
    expect(readRevisionResult(g.revision?.resultJson)).toMatchObject({
      status: "revised",
      findings: [{ code: "no_comparable_load" }],
      cards: [
        {
          item: "constraint.large",
          verdict: "warn",
          card: { unmeasured: "load", instances: 0 },
        },
      ],
      rules: { count: 6, evaluated: 6 },
    });
    expect(g.resultVersionId).toBeTruthy();
    expect(g.status).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
  });
  it("refuses disallowed edits from direct callers without writing a version", async () => {
    const g = await revise(
      [{ put: { itemId: "mapping.customers", toml: "" } }],
      false,
    );
    expect(readRevisionResult(g.revision?.resultJson)).toMatchObject({
      status: "refused",
      findings: [{ code: "EditNotAllowed" }],
    });
    expect((await call("GET", `${O}/versions`)).body.versions).toHaveLength(3);
  });
  it("keeps queued/running/retry semantics and enforces one live generation", async () => {
    Object.assign(config, { ontologyStepMs: 100, ontologyOutcome: "retry" });
    const body = { edits: [route], dryRun: true };
    const created = (
      await call("POST", `${O}/versions/ver_seed_3:revise`, body)
    ).body.generation;
    expect(created.status).toBe("ONTOLOGY_GENERATION_STATUS_QUEUED");
    expect(
      (await call("POST", `${O}/versions/ver_seed_3:revise`, body)).status,
    ).toBe(409);
    vi.setSystemTime(Date.now() + 110);
    expect(
      (await call("GET", `${O}/generations/${created.id}`)).body.generation
        .status,
    ).toBe("ONTOLOGY_GENERATION_STATUS_RUNNING");
    vi.setSystemTime(Date.now() + 100);
    // A call a retry may clear leaves it queued, with the backend's reason.
    expect(
      (await call("GET", `${O}/generations/${created.id}`)).body.generation,
    ).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      attempts: 1,
      error:
        "the ontology agent could not finish the revision; Helix will retry",
      revision: { parentVersionId: "ver_seed_3", dryRun: true },
    });
    expect(
      (await call("GET", `${O}/generations/${created.id}`)).body.generation
        .revision,
    ).not.toHaveProperty("resultJson");
    vi.setSystemTime(Date.now() + 200);
    expect(
      (await call("GET", `${O}/generations/${created.id}`)).body.generation,
    ).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      attempts: 2,
    });
  });
  it("refuses a revision measured past its budget, and resets the knob", async () => {
    await load();
    Object.assign(config, { reviseOutcome: "budget" });
    const g = await revise([constraint], false);
    expect(g).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      resultVersionId: "",
    });
    expect(readRevisionResult(g.revision?.resultJson)).toEqual({
      status: "refused",
      findings: [expect.objectContaining({ code: "budget", item_id: null })],
      cards: [],
    });
    resetState();
    expect(config).not.toHaveProperty("reviseOutcome");
  });
  it("names no revision: the backend copies the parent's goal and writes no title", async () => {
    const g = await revise();
    expect(g).toMatchObject({
      revision: { parentVersionId: "ver_seed_3" },
      title: "",
      goal: "Contracts with our customers: who we signed with and what they are billed.",
    });
    const generated = (await call("GET", `${O}/generations`)).body
      .generations as wfe.OntologyGeneration[];
    expect(
      generated.filter((x) => x.id !== g.id).map((x) => x.revision),
    ).toEqual([null, null, null, null]);
  });
  it("revises seeded version 2, whose rule counts match its evaluated items", async () => {
    const v2 = (await call("GET", `${O}/versions/ver_seed_2`)).body.version;
    const shop = readAgentBundle(v2.definition);
    const gates = Object.entries(shop.items).filter(([id]) =>
      /^(rule|constraint)\./.test(id),
    );
    expect(gates.map(([id, it]) => [id, it.verdict, it.pending])).toEqual([
      ["rule.order_products", "rule", null],
      ["constraint.return_was_ordered", "rule", null],
    ]);
    expect(v2.definition.rules).toEqual({ count: 2, evaluated: 2 });
    Object.assign(config, { ontologyStepMs: 10 });
    const created = await call("POST", `${O}/versions/ver_seed_2:revise`, {
      edits: [identifierEdit(shop, "Customer", { customer_number: "code" })],
      dryRun: true,
    });
    expect(created.status).toBe(200);
    vi.setSystemTime(Date.now() + 100);
    const g = (
      await call("GET", `${O}/generations/${created.body.generation.id}`)
    ).body.generation;
    expect(readRevisionResult(g.revision?.resultJson)).toMatchObject({
      status: "revised",
      rules: { count: 2, evaluated: 2 },
    });
  });
  it("surfaces a worker failure without storing a version", async () => {
    expect(await revise([route], false, "fail")).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      resultVersionId: "",
    });
  });
  it.each([
    {},
    { edits: [], dryRun: true },
    { edits: [route, route], dryRun: true },
    { edits: [route], dryRun: "true" },
    {
      edits: Array.from({ length: 101 }, (_, i) => ({
        put: { itemId: `extraction.r${i}`, toml: routeToml },
      })),
    },
    { edits: [{ put: { itemId: " ", toml: routeToml } }] },
    { edits: [{ put: { toml: routeToml } }] },
    { edits: [{ put: { itemId: "é".repeat(129), toml: routeToml } }] },
    {
      edits: [
        {
          put: {
            itemId: "extraction.contracts",
            toml: "é".repeat((1 << 19) + 1),
          },
        },
      ],
    },
    { edits: [{ op: { itemId: "extraction.contracts", toml: routeToml } }] },
    { edits: [{}] },
    { edits: [null], dryRun: false },
    // The old flat shape.
    {
      edits: [{ operation: "OPERATION_REMOVE", itemId: "rule.x" }],
      dryRun: true,
    },
    {
      edits: [
        { put: { itemId: "rule.x", toml: "" }, remove: { itemId: "rule.x" } },
      ],
      dryRun: true,
    },
    { edits: [{ remove: { itemId: "rule.x", toml: "" } }], dryRun: true },
    { edits: [{ remove: "rule.x" }], dryRun: true },
    { edits: [{ put: { itemId: "rule.x", toml: 1 } }], dryRun: true },
  ])("rejects malformed requests %#", async (body) =>
    expect(
      (await call("POST", `${O}/versions/ver_seed_3:revise`, body)).status,
    ).toBe(400),
  );
  it("defaults omitted dryRun to false and preserves inherited inputs across revisions", async () => {
    Object.assign(config, { ontologyStepMs: 10 });
    const created = await call("POST", `${O}/versions/ver_seed_3:revise`, {
      edits: [route],
    });
    expect(created.status).toBe(200);
    expect(created.body.generation).toMatchObject({
      revision: { parentVersionId: "ver_seed_3", dryRun: false },
      baseVersionId: "",
    });
    vi.setSystemTime(Date.now() + 100);
    const g = (
      await call("GET", `${O}/generations/${created.body.generation.id}`)
    ).body.generation;
    expect(g.status).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
    expect(g.resultVersionId).toBeTruthy();
    const again = await call(
      "POST",
      `${O}/versions/${g.resultVersionId}:revise`,
      { edits: [route], dryRun: true },
    );
    expect(again.status).toBe(200);
    expect(again.body.generation).toMatchObject({
      tables: g.tables,
      documentSetIds: g.documentSetIds,
      revision: { parentVersionId: g.resultVersionId },
    });
  });
  it("enforces scope, membership, management rights and format", async () => {
    const body = { edits: [route], dryRun: true };
    expect(
      (await call("POST", `${O}/versions/ver_seed_3:revise`, body, "usr_alan"))
        .status,
    ).toBe(403);
    expect(
      (
        await call(
          "POST",
          `${O.replace("ws_acme", "ws_other")}/versions/ver_seed_3:revise`,
          body,
        )
      ).status,
    ).toBe(403);
    expect(
      (await call("POST", `${O}/versions/missing:revise`, body)).status,
    ).toBe(404);
    expect(
      (await call("POST", `${O}/versions/ver_seed_1:revise`, body)).status,
    ).toBe(400);
    const other = await call(
      "POST",
      "/v1/workspaces/ws_acme/foundry/ontologies",
      { name: "Other", tenantId: "ten_acme_sandbox", clientToken: "other" },
    );
    expect(other.status).toBe(200);
    expect(
      (
        await call(
          "POST",
          `${O.replace("ont_acme_contracts", other.body.ontology.id)}/versions/ver_seed_3:revise`,
          body,
        )
      ).status,
    ).toBe(404);
  });
});

describe("mock engine boundary", () => {
  it("removes routes and rules while preserving other nested items and identifiers", () => {
    const result = reviseDefinition(
      fixture,
      [
        { remove: { itemId: "extraction.contracts" } },
        identifierEdit(bundle, "Customer", { email: "exact" }),
      ],
      "none",
    );
    expect(result.status).toBe("revised");
    const b = readAgentBundle(result.definition);
    expect(b.routes).toEqual({ ok: true, value: [] });
    expect(b.items["extraction.contracts"]).toBeUndefined();
    expect(
      b.ontology.ok &&
        b.ontology.value.types.find((t) => t.name === "Customer")?.identifiers,
    ).toEqual([{ prop: "email", kind: "exact" }]);
    expect(b.mappings.ok && b.mappings.value).toHaveLength(2);
  });
  it("removes a table mapping with what only it fills", () => {
    const { edits } = removeMapping(bundle, [], "invoices")!,
      r = reviseDefinition(fixture, edits, "none");
    expect(r.status).toBe("revised");
    expect(new Set(r.findings.map((f) => f.code))).toEqual(
      new Set(["no_comparable_load"]),
    );
    const b = readAgentBundle(r.definition);
    expect(b.mappings.ok && b.mappings.value.map((m) => m.name)).toEqual([
      "customers",
    ]);
    expect(b.ontology.ok && b.ontology.value.types.map((t) => t.name)).toEqual([
      "Contract",
      "Customer",
    ]);
    expect(Object.keys(b.items)).not.toEqual(
      expect.arrayContaining(["type.Invoice"]),
    );
    // Its only constraint went, and the table that held it.
    expect(toml.parse(b.ontologyToml)).not.toHaveProperty("constraints");
    // The parent is as it was.
    expect(editItems(bundle)).toHaveProperty(["type.Invoice"]);
  });
  it("removes a link with the parts listed apart", () => {
    const { edits } = removeMapping(readAgentBundle(acme), [], "invoices")!,
      r = reviseDefinition(acme, edits, "none");
    expect(r.status).toBe("revised");
    const parts = (items: object) =>
      Object.keys(items).filter((id) => id.startsWith("link.invoice_for"));
    expect(parts(readAgentBundle(acme).items)).toHaveLength(3);
    expect(parts(readAgentBundle(r.definition).items)).toEqual([]);
  });
  it("takes a subgraph's table only to drop exports of what goes", () => {
    const split = splitDefinition(fixture as any, {
        ...CONTRACTS_SPLIT,
        subgraphs: {
          ...CONTRACTS_SPLIT.subgraphs,
          billing: {
            ...CONTRACTS_SPLIT.subgraphs!.billing,
            exports: ["Invoice"],
          },
        },
      }).definition!,
      b = readAgentBundle(split),
      { edits } = removeMapping(b, [], "invoices")!,
      put = edits.find((e) => e.put)!;
    expect(put.put!.itemId).toBe("subgraph.billing");
    expect(reviseDefinition(split, edits, "none").status).toBe("revised");
    // Left as it was, nothing of it may be put.
    const billing =
        b.layout.kind === "split" &&
        b.layout.subgraphs.find((s) => s.name === "billing"),
      same = {
        put: {
          itemId: "subgraph.billing",
          toml: billing ? renderSubgraph(billing) : "",
        },
      };
    expect(reviseDefinition(split, [same], "none").findings).toContainEqual(
      expect.objectContaining({ code: "EditNotAllowed" }),
    );
  });
  it("refuses a removal that leaves a reference behind, naming each", () => {
    const r = reviseDefinition(
      fixture,
      [{ remove: { itemId: "type.Invoice" } }],
      "none",
    );
    expect(r.status).toBe("refused");
    expect(r).not.toHaveProperty("definition");
    expect(r.findings.map((f) => f.item_id)).toEqual(
      expect.arrayContaining(["mapping.invoices", "link.billed_to"]),
    );
    for (const f of r.findings) {
      expect(f.code).toBe("Validation");
      expect(f.message).toContain(`remove \`${f.item_id}\` in the same batch`);
    }
  });
  it("refuses to remove a question or a declaration alone", () => {
    const linked = structuredClone(fixture) as any;
    linked.ontology_toml = linked.ontology_toml.replace(
      "[links.signed_with]\n",
      '[links.signed_with]\nimplies = ["billed_to"]\n',
    );
    const itemId = "link.signed_with.implies.billed_to",
      r = reviseDefinition(linked, [{ remove: { itemId } }], "none");
    expect(r.findings).toEqual([
      expect.objectContaining({ code: "EditNotAllowed", item_id: itemId }),
    ]);
  });
  it("refuses a time-dependent rule it can't measure, and direct and transitively time-dependent constraints", () => {
    const time: wfe.OntologyEdit = {
      put: {
        itemId: "rule.overdue",
        toml: "[rules.overdue]\ndescription = \"Signed over 30 days ago.\"\ndatalog = 'overdue(c) :- Contract(c), c.signed_on < today - 30d.'",
      },
    };
    const unmeasured = reviseDefinition(fixture, [time], "comparable");
    expect(unmeasured.status).toBe("refused");
    expect(unmeasured).not.toHaveProperty("rules");
    expect(unmeasured).not.toHaveProperty("definition");
    expect(unmeasured.findings).toContainEqual(
      expect.objectContaining({ code: "Evaluation" }),
    );
    const indirect = large(
      '[constraints.large]\ndescription = "Overdue contracts."\nseverity = "warn"\ndatalog = \'violation(c) :- overdue(c).\'',
    );
    expect(
      reviseDefinition(fixture, [time, indirect], "comparable").findings,
    ).toContainEqual(
      expect.objectContaining({
        code: "Validation",
        message: expect.stringContaining("TimeInConstraint"),
      }),
    );
    expect(
      reviseDefinition(
        fixture,
        [
          large(
            constraintToml.replace(
              "i.amount_due > 1000000",
              "i.amount_due < today",
            ),
          ),
        ],
        "comparable",
      ).status,
    ).toBe("refused");
  });
  it("refuses a type or route edit that breaks the People enrichment item, against the item", () => {
    const sales = salesGraphBundle(sourceId("conn_acme_shop", "people"), {
        people: 16,
        usable: 9,
        email: 9,
        linkedin_url: 2,
        no_name: 1,
        shared: 2,
        conflicting: 0,
      }),
      b = readAgentBundle(sales);
    const route: wfe.OntologyEdit = {
      put: {
        itemId: "extraction.bios",
        toml: '[extractions.bios]\ndocuments = "all"\n[extractions.bios.types.Person]\nprops = ["current_title"]',
      },
    };
    for (const [edits, message] of [
      [
        [identifierEdit(b, "Person", { linkedin_url: "exact" })],
        "EnrichmentClueKind: email must be an email identifier.",
      ],
      [
        [route],
        "EnrichmentSharedOwner: current_title is already filled by documents (bios).",
      ],
    ] as const)
      expect(reviseDefinition(sales, [...edits], "none")).toEqual({
        status: "refused",
        findings: [
          { code: "Validation", item_id: "enrichment.people", message },
        ],
        cards: [],
      });
    // Removing the item with it, the edit stands.
    expect(
      reviseDefinition(
        sales,
        [
          identifierEdit(b, "Person", { linkedin_url: "exact" }),
          { remove: { itemId: "enrichment.people" } },
        ],
        "none",
      ).status,
    ).toBe("revised");
  });
  it("compares structural schemas independent of identifiers, rules and key order", () => {
    const ids = reviseDefinition(
      fixture,
      [identifierEdit(bundle, "Customer", {})],
      "comparable",
    ).definition!;
    expect(comparableSchema(fixture, ids)).toBe(true);
    expect(
      comparableSchema(fixture, { ...fixture, format: "foundry_v1" }),
    ).toBe(false);
    expect(
      comparableSchema({ ...fixture, format: "foundry_v1" }, fixture),
    ).toBe(false);
    expect(
      comparableSchema(fixture, {
        ...fixture,
        ontology_toml: fixture.ontology_toml.replace(
          'signed_on = "date"',
          'signed_on = "string"',
        ),
      }),
    ).toBe(false);
    expect(
      comparableSchema(fixture, {
        ...fixture,
        ontology_toml: fixture.ontology_toml.replace(
          'to = "Customer"',
          'to = "Invoice"',
        ),
      }),
    ).toBe(false);
  });
});

it("rewrites an unmeasured block constraint to warn in both files and draft", () => {
  const result = reviseDefinition(
    fixture,
    [large(constraintToml.replace('"warn"', '"block"'))],
    "none",
  );
  expect(result.status).toBe("revised");
  expect(result).toMatchObject({
    rules: { count: 6, evaluated: 6 },
    cards: [
      {
        item: "constraint.large",
        verdict: "warn",
        card: { unmeasured: "load" },
      },
    ],
  });
  const bundle = readAgentBundle(result.definition);
  expect(toml.parse(bundle.ontologyToml).constraints).toMatchObject({
    large: { severity: "warn" },
  });
  expect(bundle.items["constraint.large"]).toMatchObject({
    verdict: "warn",
    card: result.cards[0]!.card,
  });
  expect(bundle.items["constraint.large"]!.toml).toContain('severity = "warn"');
  const ids = reviseDefinition(
    result.definition!,
    [identifierEdit(bundle, "Customer", {})],
    "none",
  );
  expect(ids).toMatchObject({
    status: "revised",
    rules: { count: 6, evaluated: 6 },
    cards: [],
  });
  expect(
    readAgentBundle(ids.definition).items["constraint.large"]!.card,
  ).toEqual(result.cards[0]!.card);
});
it.each([
  ["none", "load"],
  ["comparable", "entities"],
] as const)(
  "refuses unmeasured derived rules on load %s and omits definition/rules",
  (load, unmeasured) => {
    const result = reviseDefinition(
      fixture,
      [
        {
          put: {
            itemId: "rule.large",
            toml: '[rules.large]\ndescription = "Large invoices."\ndatalog = "large(i) :- Invoice(i)."',
          },
        },
      ],
      load,
    );
    expect(result.status).toBe("refused");
    expect(result).not.toHaveProperty("definition");
    expect(result).not.toHaveProperty("rules");
    expect(result.findings).toContainEqual(
      expect.objectContaining({ code: "Evaluation" }),
    );
    expect(result.cards).toMatchObject([
      { item: "rule.large", verdict: "refused", card: { unmeasured } },
    ]);
  },
);
it("caps a constraint on a comparable load whose entities it didn't read at warn", () => {
  const result = reviseDefinition(
    fixture,
    [large(constraintToml.replace('"warn"', '"block"'))],
    "comparable",
  );
  expect(result).toMatchObject({
    status: "revised",
    findings: [],
    cards: [
      {
        item: "constraint.large",
        verdict: "warn",
        card: { unmeasured: "entities" },
      },
    ],
    rules: { count: 6, evaluated: 6 },
  });
  expect(
    readRevisionResult(JSON.stringify({ ...result, definition: undefined })),
  ).toMatchObject({ status: "revised" });
});
it("refuses past its budget with one finding and no cards, only when rules are measured", () => {
  const result = reviseDefinition(fixture, [constraint], "over_budget");
  expect(result).toEqual({
    status: "refused",
    findings: [
      {
        code: "budget",
        item_id: null,
        message: expect.stringContaining("budget"),
      },
    ],
    cards: [],
  });
  expect(readRevisionResult(JSON.stringify(result))).toEqual(result);
  // Nothing to measure: routes and identifiers revise as usual.
  expect(reviseDefinition(fixture, [route], "over_budget").status).toBe(
    "revised",
  );
  // An invalid edit is refused for what is wrong with it first.
  expect(
    reviseDefinition(
      fixture,
      [large('[constraints.large]\nseverity = "warn"')],
      "over_budget",
    ).findings,
  ).toMatchObject([{ code: "InvalidEdit" }]);
});
it("includes stored keys and link identities in structural comparability", () => {
  for (const part of ["key", "identity"]) {
    const ontology = toml.parse(fixture.ontology_toml) as any;
    if (part === "key") ontology.types.Customer.key = ["email"];
    else (Object.values(ontology.links)[0] as any).identity = "pair";
    expect(
      comparableSchema(fixture, {
        ...fixture,
        ontology_toml: toml.stringify(ontology),
      }),
    ).toBe(false);
  }
});

it("retains full-draft declaration counts and refuses pending evidence", () => {
  const accepted = reviseDefinition(fixture, [constraint], "none");
  const definition = accepted.definition! as wfe.AgentBundleDefinition;
  const draft = definition.draft!.draft!;
  const ontology = toml.parse(definition.ontology_toml!) as any;
  ontology.links.signed_with.symmetric = true;
  definition.ontology_toml = toml.stringify(ontology);
  definition.draft!.ontology_toml = definition.ontology_toml;
  draft.items!["link.signed_with.symmetric"] = {
    toml: "[links.signed_with]\nsymmetric = true",
    verdict: "rule",
    card: accepted.cards[0]!.card,
  };
  const edit = identifierEdit(readAgentBundle(definition), "Customer", {});
  const revised = reviseDefinition(definition, [edit], "none");
  expect(revised).toMatchObject({
    status: "revised",
    rules: { count: 7, evaluated: 7 },
  });
  draft.items!["link.signed_with.symmetric"]!.pending = "rule_evidence";
  const refused = reviseDefinition(definition, [edit], "none");
  expect(refused.status).toBe("refused");
  expect(refused).not.toHaveProperty("rules");
  expect(refused).not.toHaveProperty("definition");
});

describe("Revise on a version split into subgraphs", () => {
  // The contracts draft without the rules that read contracts and invoices
  // together, its route only finding customers, cut three ways: agreements
  // and billing both use core, and neither uses the other.
  const ontology = toml.parse(fixture.ontology_toml) as Record<string, any>;
  delete ontology.rules.contract_invoices;
  delete ontology.rules.under_contract;
  delete ontology.constraints;
  const parent = {
    ...fixture,
    rules: { count: 2, evaluated: 2 },
    ontology_toml: toml.stringify(ontology),
    mappings_toml: fixture.mappings_toml.replace(
      '[extractions.contracts.types.Customer]\nprops = ["currency"]\n',
      "[extractions.contracts.types.Customer]\n",
    ),
  };
  const cut = splitDefinition(parent, {
    subgraphs: {
      core: { description: "Customers.", exports: ["Customer"] },
      agreements: {
        description: "The contracts signed with customers.",
        uses: ["core"],
        exports: ["Contract"],
      },
      billing: {
        description: "The invoices customers are billed.",
        uses: ["core"],
      },
    },
    homes: {
      types: { Contract: "agreements", Customer: "core", Invoice: "billing" },
    },
  });
  const definition = cut.definition!;

  it("starts from a clean split", () => {
    expect(parent.mappings_toml).not.toBe(fixture.mappings_toml);
    expect(cut).toMatchObject({
      status: "revised",
      findings: [],
      rules: { count: 2, evaluated: 2 },
    });
    expect(readAgentBundle(definition).layout).toMatchObject({
      kind: "split",
      bridges: ["billed_to", "signed_with"],
      problems: [],
    });
  });

  it("refuses a put or a remove of a subgraph: they change with a partition", () => {
    const r = reviseDefinition(
      definition,
      [
        {
          put: {
            itemId: "subgraph.core",
            toml: '[subgraphs.core]\ndescription = "Everyone."\n',
          },
        },
        route,
      ],
      "none",
    );
    expect(r.status).toBe("refused");
    expect(r.findings).toEqual([
      {
        code: "EditNotAllowed",
        item_id: "subgraph.core",
        message:
          "Edit only extraction routes, rules, constraints and the People enrichment item; an existing type's identifiers, and new props that the enrichment item, a route or a mapping of the revision fills; an existing mapping's new props, bound from its table's columns; or a new link the enrichment item's work history states or a route reads. Remove those, or an existing mapping, type, link or relation; a competency question or a link's or relation's declaration only with what it refers to; subgraphs change with a partition, but for dropping exports of types the batch removes.",
      },
    ]);
  });

  it("refuses a new link whose ends' subgraphs don't use each other, as Validation with its boundary", () => {
    const edits: wfe.OntologyEdit[] = [
      {
        put: {
          itemId: "link.agreed_invoice",
          toml: '[links.agreed_invoice]\nfrom = "Contract"\nto = "Invoice"\ndescription = "The contract names the invoice."\n',
        },
      },
      {
        put: {
          itemId: "extraction.contracts",
          toml: '[extractions.contracts]\ndocuments = ["set_acme_general"]\nlinks = ["signed_with", "agreed_invoice"]\n\n[extractions.contracts.types.Contract]\ncreate = true\nprops = ["signed_on", "term_months"]\n\n[extractions.contracts.types.Customer]\n\n[extractions.contracts.types.Invoice]\n',
        },
      },
    ];
    // On the whole parent the same edits are fine.
    expect(reviseDefinition(parent, edits, "none").status).toBe("revised");
    expect(reviseDefinition(definition, edits, "none")).toEqual({
      status: "refused",
      cards: [],
      findings: [
        {
          code: "Validation",
          boundary: "link_unbridged",
          item_id: "link.agreed_invoice",
          message:
            "link `agreed_invoice` joins `Contract` (`agreements`) and `Invoice` (`billing`), and neither subgraph uses the other: add `billing` to `uses` of `agreements`, or move one of the types",
        },
        {
          code: "Validation",
          boundary: "route_resolves_hidden",
          item_id: "extraction.contracts",
          message:
            "route `contracts` of subgraph `agreements` resolves `Invoice`: `agreements` does not use `billing`: add `billing` to `uses` of `agreements`, or take `Invoice` out of the route",
        },
      ],
    });
  });

  // The L2 contract's acceptance step 8: a rule or constraint edit carries
  // its subgraph once the version declares subgraphs.
  const RULE =
      'description = "A customer is invoiced once an invoice bills it, whatever its status."\ndatalog = "invoiced(c) :- billed_to(i, c)."\n',
    CHECK =
      'description = "Invoices have an amount."\nseverity = "warn"\ndatalog = "violation(i) :- Invoice(i), i.amount_due = null."\n';
  const putOf = (itemId: string, toml: string): wfe.OntologyEdit => ({
    put: { itemId, toml },
  });

  it("refuses a rule or constraint put without its subgraph as Validation, with the boundary", () => {
    for (const [itemId, toml, what] of [
      ["rule.invoiced", `[rules.invoiced]\n${RULE}`, "rule"],
      ["constraint.amounts", `[constraints.amounts]\n${CHECK}`, "constraint"],
    ] as const)
      expect(
        reviseDefinition(definition, [putOf(itemId, toml)], "none"),
      ).toEqual({
        status: "refused",
        cards: [],
        findings: [
          {
            code: "Validation",
            boundary: "no_subgraph",
            item_id: itemId,
            message: `${what} \`${itemId.split(".")[1]}\` has no \`subgraph\`: every type, relation, rule and constraint names one once the ontology declares subgraphs; add \`subgraph = "<name>"\``,
          },
        ],
      });
  });

  it("refuses one that names a subgraph the version doesn't declare", () => {
    const r = reviseDefinition(
      definition,
      [
        putOf(
          "rule.invoiced",
          `[rules.invoiced]\nsubgraph = "biling"\n${RULE}`,
        ),
      ],
      "none",
    );
    expect(r).toEqual({
      status: "refused",
      cards: [],
      findings: [
        {
          code: "Validation",
          boundary: "unknown_subgraph",
          item_id: "rule.invoiced",
          message:
            "rule `invoiced` names subgraph `biling`, which is not declared: declare `[subgraphs.biling]`, or name one of agreements, billing, core",
        },
      ],
    });
  });

  it("takes a put that carries its subgraph: a constraint is revised into it", () => {
    const r = reviseDefinition(
      definition,
      [
        putOf(
          "constraint.amounts",
          `[constraints.amounts]\nsubgraph = "billing"\n${CHECK}`,
        ),
      ],
      "none",
    );
    expect(r.status).toBe("revised");
    const { layout } = readAgentBundle(r.definition);
    expect(layout).toMatchObject({ kind: "split", problems: [] });
    expect(
      layout.kind === "split" && layout.homes.constraints.get("amounts"),
    ).toBe("billing");
    // A rule that carries it gets past the boundary too: what stops it is
    // only the mock, which measures no derived rule.
    expect(
      reviseDefinition(
        definition,
        [
          putOf(
            "rule.invoiced",
            `[rules.invoiced]\nsubgraph = "billing"\n${RULE}`,
          ),
        ],
        "none",
      ).findings.filter((f) => f.code !== "no_comparable_load"),
    ).toEqual([
      {
        code: "Evaluation",
        item_id: "rule.invoiced",
        message:
          "Mock has no load evaluator; derived rules require measurements.",
      },
    ]);
  });

  it("moves a constraint to another subgraph, and refuses where it can't read", () => {
    const at = (subgraph: string) =>
      reviseDefinition(
        definition,
        [
          putOf(
            "constraint.amounts",
            `[constraints.amounts]\nsubgraph = "${subgraph}"\n${CHECK}`,
          ),
        ],
        "none",
      );
    // Agreements doesn't use billing, whose Invoice the constraint reads.
    expect(at("agreements")).toMatchObject({
      status: "refused",
      findings: [
        {
          code: "Validation",
          boundary: "rule_reads_hidden",
          item_id: "constraint.amounts",
          message:
            "constraint `amounts` of subgraph `agreements` reads `Invoice`: `agreements` does not use `billing`: add `billing` to `uses` of `agreements`, or move the constraint",
        },
      ],
    });
  });

  it("refuses a put that names a subgraph on a version that declares none", () => {
    const r = reviseDefinition(
      parent,
      [
        putOf(
          "constraint.amounts",
          `[constraints.amounts]\nsubgraph = "billing"\n${CHECK}`,
        ),
      ],
      "none",
    );
    expect(r).toEqual({
      status: "refused",
      cards: [],
      findings: [
        {
          code: "Validation",
          boundary: "subgraph_without_subgraphs",
          item_id: "constraint.amounts",
          message:
            "constraint `amounts` names subgraph `billing`, but the ontology declares no subgraphs: remove the `subgraph` key",
        },
      ],
    });
    // Without the key it is revised, as it always was.
    expect(
      reviseDefinition(
        parent,
        [putOf("constraint.amounts", `[constraints.amounts]\n${CHECK}`)],
        "none",
      ).status,
    ).toBe("revised");
  });

  it("revises an edit that stays inside its boundaries, and keeps the split", () => {
    // Its route, reading every set.
    const everySet: wfe.OntologyEdit = {
      put: {
        itemId: "extraction.contracts",
        toml: '[extractions.contracts]\ndocuments = "all"\nlinks = ["signed_with"]\n\n[extractions.contracts.types.Contract]\ncreate = true\nprops = ["signed_on", "term_months"]\n\n[extractions.contracts.types.Customer]\n',
      },
    };
    const r = reviseDefinition(definition, [everySet], "none");
    expect(r.status).toBe("revised");
    expect(readAgentBundle(r.definition).layout).toMatchObject({
      kind: "split",
      problems: [],
    });
  });
});
