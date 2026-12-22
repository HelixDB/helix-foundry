import { describe, expect, it } from "vitest";
import { subgraphDigests } from "../../mock/subgraph-digests";

// The mock's subgraph digests: what changes one, and what doesn't.

const ONTOLOGY = `
[subgraphs.core]
description = "Customers."
exports = ["Customer"]

[subgraphs.billing]
description = "Invoices."
uses = ["core"]

[types.Customer]
subgraph = "core"
description = "A customer."

[types.Note]
subgraph = "core"
description = "A note."

[types.Invoice]
subgraph = "billing"
description = "An invoice."
`;
const digests = (toml: string, mappings = "") =>
  Object.fromEntries(subgraphDigests(toml, mappings));

describe("the mock's subgraph digests", () => {
  it("are none for a version that isn't split, or doesn't parse", () => {
    expect(subgraphDigests('[types.A]\ndescription = "A."\n', "").size).toBe(0);
    expect(subgraphDigests("[subgraphs.core\n", "").size).toBe(0);
  });

  it("give each subgraph its own sha256 digest", () => {
    const d = digests(ONTOLOGY);
    expect(Object.keys(d).sort()).toEqual(["billing", "core"]);
    for (const v of Object.values(d))
      expect(v).toMatch(/^sha256:[0-9a-f]{64}$/);
    expect(d.core).not.toBe(d.billing);
  });

  it("are the same under a rename, and whatever order a table's keys are in", () => {
    const renamed = ONTOLOGY.replaceAll("core", "shared");
    const before = digests(ONTOLOGY),
      after = digests(renamed);
    expect([after.shared, after.billing]).toEqual([
      before.core,
      before.billing,
    ]);
    const reordered = ONTOLOGY.replace(
      'subgraph = "core"\ndescription = "A customer."',
      'description = "A customer."\nsubgraph = "core"',
    );
    expect(digests(reordered)).toEqual(before);
  });

  it("change with a subgraph's own items and description, and nothing else's", () => {
    const before = digests(ONTOLOGY);
    const note = digests(ONTOLOGY.replace("A note.", "A note on a customer."));
    expect(note.core).not.toBe(before.core);
    // billing reads only what core exports, not its notes.
    expect(note.billing).toBe(before.billing);
    const described = digests(
      ONTOLOGY.replace('description = "Invoices."', 'description = "Bills."'),
    );
    expect(described.core).toBe(before.core);
    expect(described.billing).not.toBe(before.billing);
  });

  it("change for a subgraph when a type it reads from another changes", () => {
    const before = digests(ONTOLOGY);
    const after = digests(
      ONTOLOGY.replace("A customer.", "A customer who signed."),
    );
    expect(after.core).not.toBe(before.core);
    expect(after.billing).not.toBe(before.billing);
  });
});
