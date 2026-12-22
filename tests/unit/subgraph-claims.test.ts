import { describe, expect, it } from "vitest";
import {
  claimsOf,
  expand,
  givesState,
  readSplit,
  stateOf,
  subgraphAccess,
  without,
  type Split,
} from "../../mock/subgraph-claims";

// What the mock's subgraph grants give (mock/subgraph-claims.ts), as the
// backend's access.Claims and sourceaccess's versionReads work it out:
// tables by their mappings, table files by the set they are in now (or
// a move's), route sets, a source two subgraphs read only with both, and
// the five states.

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
const where = (d: string) => ({ doc_file: "set_files" })[d];

describe("subgraph claims", () => {
  const claims = claimsOf(split, where);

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
    const moved = claimsOf(split, where, new Map([["doc_file", "set_board"]]));
    expect(expand(moved, new Set(["core"]))).toContainEqual(set("set_board"));
    expect(expand(moved, new Set(["core"]))).not.toContainEqual(
      set("set_files"),
    );
  });

  it("drops what a change takes away", () => {
    const gone = without(claims, (t) => t.table === "invoices");
    expect(expand(gone, new Set(["billing"]))).toEqual([]);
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
    expect(claimsOf({ kind: "unreadable" }, where).by.size).toBe(0);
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
