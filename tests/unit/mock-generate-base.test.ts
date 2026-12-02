import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { parse } from "smol-toml";
import type { HttpMethod } from "@/shared/route-template";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { ontologyVersion } from "../../mock/routes/ontology";
import {
  describeItem,
  extendDraft,
  removedItems,
} from "../../mock/routes/ontology-agent";
import { config, db, resetState } from "../../mock/state";
import contractsBundle from "../../mock/fixtures/agent-bundle-contracts.json";

// The mock's :generate builds on a version as the backend's
// generationBase decides (api/ontology_generations.go), refusing with the
// same codes and words, and its agent extends the base's items.

const ws = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts";
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<MockReply & { body: any }> {
  for (const r of routes) {
    if (r.method !== method) continue;
    const names: string[] = [];
    const pattern = r.path.replace(/\{(\w+)\}/g, (_, n) => {
      names.push(n);
      return "([^/:]+)";
    });
    const m = new RegExp(`^${pattern}$`).exec(path.split("?")[0]!);
    if (!m) continue;
    return (await r.handle({
      method,
      path,
      params: Object.fromEntries(names.map((n, i) => [n, m[i + 1]!])),
      query: new URLSearchParams(path.split("?")[1] || ""),
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no route for ${method} ${path}`);
}

// Runs a generation to its end and returns it with its version.
async function drafted(g: { id: string; createdAt: string }) {
  vi.setSystemTime(Date.parse(g.createdAt) + 60_000);
  const done = (await call("GET", `${ws}/generations/${g.id}`)).body.generation;
  const version = done.resultVersionId
    ? (await call("GET", `${ws}/versions/${done.resultVersionId}`)).body.version
    : undefined;
  return { done, version };
}
const itemIds = (v: any) => Object.keys(v.definition.draft.draft.items).sort();

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-18T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("the mock's generate builds on a version", () => {
  it("starts over by default while the current version is hand-written", async () => {
    // Customer contracts' current version 1 is Definition v1.
    const g = (await call("POST", `${ws}:generate`, {})).body.generation;
    expect(g).toMatchObject({
      baseVersionId: "ver_seed_1",
      extendsBase: false,
      // It didn't ask to: asking again takes the default then.
      fromScratch: false,
    });
  });

  it("builds on the current version when it is a finished draft, keeping every item", async () => {
    await call("POST", `${ws}:set-current`, {
      versionId: "ver_seed_3",
      expectedCurrentVersionId: "ver_seed_1",
    });
    const g = (
      await call("POST", `${ws}:generate`, {
        connectorIds: ["conn_acme_stripe", "conn_acme_shop"],
      })
    ).body.generation;
    expect(g).toMatchObject({ baseVersionId: "ver_seed_3", extendsBase: true });
    const base = (await call("GET", `${ws}/versions/ver_seed_3`)).body.version;
    const { done, version } = await drafted(g);
    expect(done.status).toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
    // Every item of v3, as it was, and what the shop's tables add.
    const items = version.definition.draft.draft.items;
    for (const [id, item] of Object.entries(base.definition.draft.draft.items))
      expect(items[id]).toEqual(item);
    expect(itemIds(version).length).toBeGreaterThan(itemIds(base).length);
    expect(version.definition.ontology_toml).toContain("[types.Contract]");
    expect(version.definition).not.toHaveProperty("parent_version_id");
    // Its files parse and hold the base's types beside the new ones.
    const types = parse(version.definition.ontology_toml).types as object;
    expect(Object.keys(types)).toEqual(
      expect.arrayContaining(["Contract", "Customer", "Invoice"]),
    );
  });

  it("starts over when asked, and builds on another version when named", async () => {
    await call("POST", `${ws}:set-current`, {
      versionId: "ver_seed_3",
      expectedCurrentVersionId: "ver_seed_1",
    });
    const scratch = (
      await call("POST", `${ws}:generate`, { fromScratch: true })
    ).body.generation;
    expect(scratch).toMatchObject({
      baseVersionId: "ver_seed_3",
      extendsBase: false,
      fromScratch: true,
    });
    resetState();
    const named = (
      await call("POST", `${ws}:generate`, { baseVersionId: "ver_seed_2" })
    ).body.generation;
    expect(named).toMatchObject({
      baseVersionId: "ver_seed_2",
      extendsBase: true,
    });
    // The current version stays current.
    expect((await call("GET", ws)).body.ontology.currentVersionId).toBe(
      "ver_seed_1",
    );
  });

  it("refuses as the backend does", async () => {
    const refused = async (body: object) => {
      const r = await call("POST", `${ws}:generate`, body);
      return [r.status, r.body.message];
    };
    expect(
      await refused({ fromScratch: true, baseVersionId: "ver_seed_3" }),
    ).toEqual([
      400,
      "from_scratch starts over from the sources and base_version_id builds on a version: send one or the other",
    ]);
    expect(await refused({ baseVersionId: "ver_nope" })).toEqual([
      404,
      "ontology version not found",
    ]);
    // Another ontology's version is none of this one's.
    expect(await refused({ baseVersionId: "ver_sales_1" })).toEqual([
      404,
      "ontology version not found",
    ]);
    expect(await refused({ baseVersionId: "ver_seed_1" })).toEqual([
      400,
      "version 1 can't be built on: it is a hand-written definition, not an ontology agent draft. Choose a finished draft to build on, or start over from the sources (from_scratch)",
    ]);
    expect(
      await refused({
        sample: "acme",
        connectorIds: ["conn_x"],
        documentSetIds: ["set_x"],
        baseVersionId: "ver_seed_3",
      }),
    ).toEqual([
      400,
      "a sample is drafted as it comes and builds on no version: leave base_version_id unset",
    ]);
  });

  it("fails for good, in the backend's words, when the base went", async () => {
    const g = (
      await call("POST", `${ws}:generate`, { baseVersionId: "ver_seed_2" })
    ).body.generation;
    // As if deleted before the worker ran (no route deletes a version).
    ontologyVersion("ont_acme_contracts", "ver_seed_2")!.id = "ver_gone";
    const { done, version } = await drafted(g);
    expect(version).toBeUndefined();
    expect(done).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      error:
        "Foundry could not build on the version chosen: it was deleted. Generate again and choose Start over from the sources.",
    });
  });

  it("drops the items ontologyDropOnExtend names, from the items and the files", async () => {
    Object.assign(config, {
      ontologyDropOnExtend: ["type.Contract", "rule.invoiced", "cq.CQ1"],
    });
    const g = (
      await call("POST", `${ws}:generate`, { baseVersionId: "ver_seed_3" })
    ).body.generation;
    const { version } = await drafted(g);
    const ids = itemIds(version);
    expect(ids).not.toContain("type.Contract");
    expect(ids).not.toContain("rule.invoiced");
    expect(ids).not.toContain("cq.CQ1");
    expect(ids).toContain("type.Customer");
    const ontology = parse(version.definition.ontology_toml) as any;
    expect(ontology.types).not.toHaveProperty("Contract");
    expect(ontology.rules).not.toHaveProperty("invoiced");
    expect(ontology.version).toBe("draft");
    // Making it current lists them on Founder's card, as the backend does.
    const base = (await call("GET", `${ws}/versions/ver_seed_3`)).body.version;
    expect(
      removedItems(base.definition, version.definition).map((i) => i.id),
    ).toEqual(["cq.CQ1", "rule.invoiced", "type.Contract"]);
    // A reset clears the knob.
    resetState();
    expect(config).not.toHaveProperty("ontologyDropOnExtend");
  });
});

describe("extendDraft", () => {
  it("keeps the base's files byte for byte when nothing is added or dropped", () => {
    const out = extendDraft(contractsBundle, undefined, "");
    expect(out.ontology_toml).toBe(contractsBundle.ontology_toml);
    expect(out.mappings_toml).toBe(contractsBundle.mappings_toml);
    expect(out.draft?.draft?.items).toEqual(contractsBundle.draft.draft.items);
  });
});

describe("describeItem and removedItems", () => {
  it("name items as the backend's DescribeItem", () => {
    expect(describeItem("type.Customer")).toEqual({
      kind: "type",
      name: "Customer",
    });
    expect(describeItem("extraction.contracts")).toEqual({
      kind: "document route",
      name: "contracts",
    });
    expect(describeItem("link.contact_at.cardinality")).toEqual({
      kind: "link",
      name: "contact_at (cardinality)",
    });
    expect(describeItem("odd")).toEqual({ kind: "item", name: "odd" });
    expect(describeItem("gap.G1")).toEqual({ kind: "item", name: "gap.G1" });
  });

  it("compare only two agent drafts", () => {
    expect(removedItems({ format: "foundry_v1" }, contractsBundle)).toEqual([]);
    expect(removedItems(contractsBundle, contractsBundle)).toEqual([]);
  });
});
