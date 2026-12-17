import { describe, expect, it } from "vitest";
import {
  cardStartsMinimised,
  gettingStarted,
  gettingStartedKey,
  ownOntologies,
  parseGettingStartedState,
} from "@/web/areas/ontology/production-model";

describe("gettingStartedKey", () => {
  it("is per workspace", () => {
    expect(gettingStartedKey("ws1")).toBe("foundry.getting-started.v1:ws1");
  });
});

describe("parseGettingStartedState", () => {
  it("reads what it wrote", () => {
    expect(parseGettingStartedState('{"minimised":true}')).toEqual({
      minimised: true,
    });
    expect(parseGettingStartedState('{"minimised":false}')).toEqual({
      minimised: false,
    });
  });

  it("tolerates anything else", () => {
    for (const raw of [
      "",
      "{not json",
      "null",
      "1",
      '"minimised"',
      "[true]",
      '{"minimised":"yes"}',
      '{"copied":true}',
    ])
      expect(parseGettingStartedState(raw), raw).toEqual({ minimised: false });
  });
});

describe("ownOntologies", () => {
  const sample = { id: "s" };

  it("can't tell before the list and the sample are read", () => {
    expect(ownOntologies(undefined, null)).toBeUndefined();
    expect(ownOntologies(undefined, sample)).toBeUndefined();
    expect(ownOntologies([{ id: "o" }], undefined)).toBeUndefined();
  });

  it("leaves the sample out", () => {
    expect(ownOntologies([sample], sample)).toEqual([]);
    expect(ownOntologies([sample, { id: "o" }], sample)).toEqual([{ id: "o" }]);
  });

  it("keeps every ontology without a sample, and none is none", () => {
    expect(ownOntologies([{ id: "o" }], null)).toEqual([{ id: "o" }]);
    expect(ownOntologies([], null)).toEqual([]);
  });
});

describe("gettingStarted", () => {
  const states = (p: ReturnType<typeof gettingStarted>) =>
    p.steps.map((s) => s.state);
  const loaded = (id: string) => ({ id, currentLoad: { id: `l_${id}` } });

  it("starts on loading, through the wizard without an own ontology", () => {
    const p = gettingStarted([], "sample", false);
    expect(p.done).toBe(0);
    expect(p.current).toBe("load");
    expect(states(p)).toEqual(["current", "upcoming"]);
    expect(p.load).toEqual({ kind: "create" });
    expect(p.ask).toBeNull();
  });

  it("loads the open ontology when it is own and nothing is loaded", () => {
    const own = [{ id: "a" }, { id: "b", currentLoad: null }];
    expect(gettingStarted(own, "b", false).load).toEqual({
      kind: "load",
      ontologyId: "b",
    });
    // On the sample, the first own one.
    expect(gettingStarted(own, "sample", false).load).toEqual({
      kind: "load",
      ontologyId: "a",
    });
  });

  it("follows the first load while it runs, and offers another once it ended", () => {
    for (const status of ["queued", "running"])
      expect(
        gettingStarted([{ id: "a", lastLoad: { status } }], "a", false).load,
      ).toEqual({ kind: "loading", ontologyId: "a" });
    for (const status of ["failed", "cancelled", "budget_exhausted"])
      expect(
        gettingStarted([{ id: "a", lastLoad: { status } }], "a", false).load,
      ).toEqual({ kind: "load", ontologyId: "a" });
  });

  it("doesn't count an ontology without a current load, nor an empty one's id", () => {
    const p = gettingStarted([{ id: "a", currentLoad: { id: "" } }], "a", true);
    expect(p.done).toBe(0);
    expect(p.current).toBe("load");
    expect(p.ask).toBeNull();
  });

  it("moves on to asking once an own ontology is loaded", () => {
    const p = gettingStarted([{ id: "a" }, loaded("b")], "a", false);
    expect(p.done).toBe(1);
    expect(p.current).toBe("ask");
    expect(states(p)).toEqual(["done", "current"]);
    expect(p.load).toBeNull();
    // Asked of the loaded one, since the open one holds nothing.
    expect(p.ask).toBe("b");
  });

  it("asks the open ontology when it is own and loaded", () => {
    expect(gettingStarted([loaded("a"), loaded("b")], "b", false).ask).toBe(
      "b",
    );
    expect(
      gettingStarted([loaded("a"), loaded("b")], "sample", false).ask,
    ).toBe("a");
  });

  it("keeps asking to come until something is loaded, even once asked", () => {
    const p = gettingStarted([{ id: "a" }], "a", true);
    expect(p.done).toBe(0);
    expect(states(p)).toEqual(["current", "upcoming"]);
  });

  it("has no current step once both are done", () => {
    const p = gettingStarted([loaded("a")], "a", true);
    expect(p.done).toBe(2);
    expect(p.current).toBeNull();
    expect(states(p)).toEqual(["done", "done"]);
  });

  it("names the steps", () => {
    expect(gettingStarted([], "s", false).steps.map((s) => s.title)).toEqual([
      "Load your own data",
      "Ask it a question",
    ]);
  });
});

describe("cardStartsMinimised", () => {
  it("starts open only where it fits, with a step left, not left minimised", () => {
    expect(cardStartsMinimised(false, false, true)).toBe(false);
  });

  it("starts minimised for any of the three", () => {
    expect(cardStartsMinimised(true, false, true)).toBe(true);
    expect(cardStartsMinimised(false, true, true)).toBe(true);
    expect(cardStartsMinimised(false, false, false)).toBe(true);
  });
});
