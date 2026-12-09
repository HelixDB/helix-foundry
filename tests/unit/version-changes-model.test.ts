import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import type { OntologyVersion } from "@/shared/wfe";
import {
  DEFINITION_KINDS,
  changeGroups,
  changesText,
  definitionChanges,
  unchanged,
  type DefinitionChanges,
} from "@/web/areas/ontology/version-changes-model";

// The backend's cases (ontologyagent.VersionDefinitionChanges reads them too),
// so the site and the Helix MCP name the same changes.
type Stored = { format: "agent_bundle" | "foundry_v1"; definition: unknown };
const { cases } = JSON.parse(
  readFileSync("backend/ontologyagent/testdata/version_changes.json", "utf8"),
) as {
  cases: {
    name: string;
    base: Stored;
    next: Stored;
    want: DefinitionChanges | null;
  }[];
};

const version = (id: string, s: Stored): OntologyVersion => ({
  id,
  format:
    s.format === "agent_bundle"
      ? "ONTOLOGY_FORMAT_AGENT_BUNDLE"
      : "ONTOLOGY_FORMAT_FOUNDRY_V1",
  definition: s.definition as OntologyVersion["definition"],
});

describe("definitionChanges", () => {
  it("has the backend's cases", () => expect(cases.length).toBeGreaterThan(5));

  it.each(cases.map((c) => [c.name, c] as const))("%s", (_, c) => {
    const got = definitionChanges(version("a", c.base), version("b", c.next));
    expect(got ?? null).toEqual(c.want);
  });

  it("covers every kind in the cases, added, changed and removed", () => {
    const seen = (key: keyof DefinitionChanges) =>
      new Set(cases.flatMap((c) => c.want?.[key] ?? []).map((i) => i.kind));
    for (const kind of DEFINITION_KINDS.map((k) => k.kind)) {
      expect(seen("added").has(kind) || seen("removed").has(kind)).toBe(true);
    }
    for (const key of ["added", "changed", "removed"] as const)
      expect(seen(key).size).toBeGreaterThan(2);
  });

  it("reads a version without its definition, as a list gives it, as not comparable", () => {
    const listed: OntologyVersion = {
      id: "a",
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
    };
    const full = version("b", cases[0]!.base);
    expect(definitionChanges(listed, full)).toBeUndefined();
    expect(definitionChanges(full, listed)).toBeUndefined();
  });

  it("tells formats apart by the definition's own format when the WFE gives none", () => {
    const agent = cases[0]!.base.definition;
    expect(
      definitionChanges(
        { id: "a", definition: agent as OntologyVersion["definition"] },
        version("b", cases[0]!.base),
      ),
    ).toEqual({ added: [], changed: [], removed: [] });
  });

  it("compares big integers and dates in TOML", () => {
    const v = (ontology: string) =>
      version("v", {
        format: "agent_bundle",
        definition: { ontology_toml: ontology, mappings_toml: "" },
      });
    const big =
      '[types.A]\nprops = { a = "string" }\nmax = 9007199254740993\nsince = 2024-01-02\n';
    expect(definitionChanges(v(big), v(big))).toEqual({
      added: [],
      changed: [],
      removed: [],
    });
    expect(
      definitionChanges(v(big), v(big.replace("2024-01-02", "2024-01-03"))),
    ).toEqual({
      added: [],
      changed: [{ kind: "type", name: "A" }],
      removed: [],
    });
  });
});

describe("changeGroups", () => {
  it("groups by kind in list order, leaving out kinds with none", () => {
    expect(
      changeGroups([
        { kind: "rule", name: "late" },
        { kind: "prop", name: "Order.eta" },
        { kind: "type", name: "Order" },
        { kind: "rule", name: "early" },
      ]),
    ).toEqual([
      { kind: "type", label: "Types", names: ["Order"] },
      { kind: "prop", label: "Properties", names: ["Order.eta"] },
      { kind: "rule", label: "Rules", names: ["late", "early"] },
    ]);
    expect(changeGroups([])).toEqual([]);
  });
});

describe("changesText and unchanged", () => {
  const item = { kind: "type" as const, name: "A" };
  it("says only the lists that hold some", () => {
    expect(
      changesText({ added: [item, item], changed: [item], removed: [item] }),
    ).toBe("2 added, 1 changed, and 1 removed");
    expect(changesText({ added: [], changed: [item], removed: [] })).toBe(
      "1 changed",
    );
    expect(changesText({ added: [], changed: [], removed: [] })).toBe(
      "No changes",
    );
  });
  it("is unchanged only with all three empty", () => {
    expect(unchanged({ added: [], changed: [], removed: [] })).toBe(true);
    expect(unchanged({ added: [], changed: [], removed: [item] })).toBe(false);
    expect(unchanged({ added: [item], changed: [], removed: [] })).toBe(false);
    expect(unchanged({ added: [], changed: [item], removed: [] })).toBe(false);
  });
});
