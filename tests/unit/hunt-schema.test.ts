import { describe, expect, it } from "vitest";
import contractsBundle from "../../mock/fixtures/agent-bundle-contracts.json";
import type { OntologyVersion } from "../../src/shared/wfe";
import {
  huntSchemaOf,
  versionQuestions,
} from "../../src/web/areas/decisions/hunt-schema";

const agent = {
  id: "v",
  format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
  definition: contractsBundle,
} as unknown as OntologyVersion;

describe("the builder's view of a version", () => {
  it("reads types, prop kinds, identifiers and links", () => {
    const s = huntSchemaOf(agent);
    expect([...s.types.keys()].sort()).toEqual([
      "Contract",
      "Customer",
      "Invoice",
    ]);
    expect([...s.types.get("Invoice")!.props]).toEqual([
      ["amount_due", "number"],
      ["created_at", "datetime"],
      ["invoice_id", "text"],
      ["status", "text"],
    ]);
    expect(s.types.get("Contract")!.props.get("signed_on")).toBe("date");
    expect(s.types.get("Customer")!.identifiers).toEqual([
      "customer_id",
      "email",
    ]);
    expect(s.links).toContainEqual({
      name: "billed_to",
      from: "Invoice",
      to: "Customer",
    });
  });
  it("has nothing for no version, another format or an ontology that does not read", () => {
    expect(huntSchemaOf(null).types.size).toBe(0);
    expect(huntSchemaOf(undefined).links).toEqual([]);
    expect(
      huntSchemaOf({
        id: "v",
        format: "ONTOLOGY_FORMAT_FOUNDRY_V1",
      } as OntologyVersion).types.size,
    ).toBe(0);
    const broken = {
      ...agent,
      definition: { ...contractsBundle, ontology_toml: "not [ toml" },
    } as unknown as OntologyVersion;
    expect(huntSchemaOf(broken).types.size).toBe(0);
  });
  it("lists competency questions", () => {
    expect(versionQuestions(null)).toEqual([]);
    expect(
      versionQuestions({
        id: "v",
        format: "ONTOLOGY_FORMAT_FOUNDRY_V1",
      } as OntologyVersion),
    ).toEqual([]);
    const asked = {
      ...agent,
      definition: {
        ...contractsBundle,
        questions: [
          { id: "q1", text: "Which deals did we pass on?" },
          { id: "q2" },
        ],
      },
    } as unknown as OntologyVersion;
    expect(versionQuestions(asked)).toEqual(["Which deals did we pass on?"]);
  });
});
