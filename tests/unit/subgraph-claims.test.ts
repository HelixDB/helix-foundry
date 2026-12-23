import { describe, expect, it } from "vitest";
import {
  claimsOf,
  expand,
  givesState,
  readSplit,
  stateOf,
  subgraphAccess,
  type Live,
  type Split,
} from "../../mock/subgraph-claims";

// What the mock's subgraph grants give (mock/subgraph-claims.ts), as the
// backend's access.Claims and sourceaccess's versionReads work it out:
// tables by their mappings, table files by the set they are in now (or
// a move's), route sets, a source two subgraphs read only with both,
// nothing of what is deleted since, and the five states.

const table = (t: string) => ({
  kind: "KIND_TABLE" as const,
  connectorId: "conn_stripe",
  table: t,
});
const set = (id: string) => ({
  kind: "KIND_DOCUMENT_SET" as const,
  documentSetId: id,
});
const member = (
  name: string,
  sources: string[],
  extra: { sets?: string[]; allSets?: boolean } = {},
) => ({
  name,
  description: "",
  uses: [],
  types: [],
  sources,
  sets: extra.sets || [],
  allSets: !!extra.allSets,
});
const split: Split = {
  kind: "split",
  enriches: false,
  members: [
    member("billing", ["src_inv", "src_shared"]),
    member("core", ["src_cus", "src_shared", "doc_file", "doc_gone"], {
      allSets: true,
    }),
    member("notes", [], { sets: ["set_notes"] }),
  ],
  tables: [
    { connectorId: "conn_stripe", table: "invoices", source: "src_inv" },
    { connectorId: "conn_stripe", table: "customers", source: "src_cus" },
    { connectorId: "conn_stripe", table: "events", source: "src_shared" },
  ],
  files: ["doc_file"],
  scope: ["set_general"],
};
const live = (
  over: Partial<{
    connectors: string[];
    sets: string[];
    files: Record<string, { setId: string; deleted: boolean }>;
  }> = {},
): Live => ({
  connectors: new Set(over.connectors || ["conn_stripe"]),
  sets: new Set(
    over.sets || ["set_files", "set_general", "set_notes", "set_board"],
  ),
  fileAt: (d) =>
    (over.files || { doc_file: { setId: "set_files", deleted: false } })[d],
});

describe("subgraph claims", () => {
  const claims = claimsOf(split, live());

  it("gives a subgraph's own sources, a shared one only with every sharer", () => {
    expect(expand(claims, new Set(["billing"]))).toEqual([table("invoices")]);
    expect(expand(claims, new Set(["billing", "core"]))).toEqual([
      table("customers"),
      table("events"),
      table("invoices"),
      set("set_files"),
      set("set_general"),
    ]);
    expect(expand(claims, new Set(["notes"]))).toEqual([set("set_notes")]);
    expect(expand(claims, new Set())).toEqual([]);
  });

  it("reads a table file in the set a move puts it in", () => {
    const moved = claimsOf(split, live(), new Map([["doc_file", "set_board"]]));
    expect(expand(moved, new Set(["core"]))).toContainEqual(set("set_board"));
    expect(expand(moved, new Set(["core"]))).not.toContainEqual(
      set("set_files"),
    );
  });

  const all = new Set(["billing", "core", "notes"]);

  it("gives nothing of a deleted connector, and what is left as before", () => {
    const gone = claimsOf(split, live({ connectors: [] }));
    expect(expand(gone, new Set(["billing"]))).toEqual([]);
    expect(expand(gone, all)).toEqual([
      set("set_files"),
      set("set_general"),
      set("set_notes"),
    ]);
    expect(gone.unresolved).toEqual(
      new Map([
        ["billing", 2],
        ["core", 3],
      ]),
    );
  });

  it("gives nothing of a deleted set: a route naming it counts it gone, one reading every set doesn't", () => {
    const gone = claimsOf(split, live({ sets: ["set_files"] }));
    expect(expand(gone, all)).toEqual([
      table("customers"),
      table("events"),
      table("invoices"),
      set("set_files"),
    ]);
    expect(gone.unresolved).toEqual(
      new Map([
        ["core", 1],
        ["notes", 1],
      ]),
    );
  });

  it("keeps a deleted table file's set its subgraph's, giving it to no one else", () => {
    // core's file is in the set notes' route reads: only both read the set,
    // before the file is deleted and after, since the load holds its rows.
    const at = (deleted: boolean) =>
      claimsOf(
        split,
        live({ files: { doc_file: { setId: "set_notes", deleted } } }),
      );
    for (const c of [at(false), at(true)]) {
      expect(expand(c, new Set(["notes"]))).toEqual([]);
      expect(expand(c, new Set(["notes", "core"]))).toContainEqual(
        set("set_notes"),
      );
    }
    expect(stateOf(split, at(true), "notes").state).toBe(
      "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE",
    );
    expect(stateOf(split, at(true), "core").unresolvedSources).toBe(2);
    expect(subgraphAccess(split, at(true))[2]).toMatchObject({
      name: "notes",
      targets: [],
      shared: [{ target: set("set_notes"), subgraphs: ["core", "notes"] }],
    });
    // Read by no live source, the set is no one's, and isn't listed.
    const alone = claimsOf(
      split,
      live({ files: { doc_file: { setId: "set_files", deleted: true } } }),
    );
    expect(expand(alone, all)).not.toContainEqual(set("set_files"));
    expect(
      subgraphAccess(split, alone).flatMap((s) => s.targets),
    ).not.toContainEqual(set("set_files"));
    // Nothing moves a deleted file.
    expect(
      claimsOf(
        split,
        live({ files: { doc_file: { setId: "set_notes", deleted: true } } }),
        new Map([["doc_file", "set_board"]]),
      ),
    ).toEqual(at(true));
  });

  it("states what a grant gives, failing closed", () => {
    expect(stateOf(split, claims, "billing")).toEqual({
      state: "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE",
      unresolvedSources: 0,
    });
    // core's table file that is gone resolves to nothing.
    expect(stateOf(split, claims, "core")).toEqual({
      state: "FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED",
      unresolvedSources: 1,
    });
    expect(stateOf(split, claims, "usage").state).toBe(
      "FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION",
    );
    expect(stateOf({ kind: "whole" }, claims, "billing").state).toBe(
      "FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION",
    );
    expect(stateOf({ kind: "unreadable" }, claims, "billing").state).toBe(
      "FOUNDRY_SUBGRAPH_GRANT_STATE_UNREADABLE",
    );
    expect(stateOf(undefined, claims, "billing").state).toBe(
      "FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD",
    );
    expect(
      [
        "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE",
        "FOUNDRY_SUBGRAPH_GRANT_STATE_UNRESOLVED",
        "FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD",
        "FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION",
        "FOUNDRY_SUBGRAPH_GRANT_STATE_UNREADABLE",
      ].map((s) => givesState(s as never)),
    ).toEqual([true, true, false, false, false]);
  });

  it("lists each subgraph with what it reads alone and with others", () => {
    const listed = subgraphAccess(split, claims);
    expect(listed.map((s) => s.name)).toEqual(["billing", "core", "notes"]);
    expect(listed[0]).toMatchObject({
      targets: [table("invoices")],
      shared: [{ target: table("events"), subgraphs: ["billing", "core"] }],
    });
    expect(subgraphAccess({ kind: "whole" }, claims)).toEqual([]);
    expect(claimsOf({ kind: "unreadable" }, live()).by.size).toBe(0);
  });

  it("reads a version that stores no subgraphs, or isn't an agent bundle, as whole", () => {
    const facts = {
      definition: {},
      stored: [],
      tables: [],
      files: [],
      scope: [],
    };
    expect(
      readSplit({ ...facts, format: "ONTOLOGY_FORMAT_AGENT_BUNDLE" }).kind,
    ).toBe("whole");
    expect(
      readSplit({
        ...facts,
        format: "ONTOLOGY_FORMAT_FOUNDRY_V1",
        stored: [{ name: "billing" }],
      }).kind,
    ).toBe("whole");
    // One that stores subgraphs its files don't declare can't be read.
    expect(
      readSplit({
        ...facts,
        format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
        stored: [{ name: "billing" }],
      }).kind,
    ).toBe("unreadable");
  });
});
