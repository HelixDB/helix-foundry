import { describe, expect, it } from "vitest";

import {
  explorerReducer,
  initialExplorerState,
  restingState,
} from "@/web/areas/explore/explorer/lib/graph-store";
import {
  KEPT_FOR_MS,
  KEPT_GRAPHS,
  KeptGraphs,
  type KeptGraph,
} from "@/web/areas/explore/explorer/lib/kept-graphs";
import { newSeedingState } from "@/web/areas/explore/explorer/lib/seeding";

const left = (revision: string): KeptGraph => ({
  graph: {
    state: initialExplorerState(),
    revision,
    seeding: newSeedingState(),
    canShowMore: false,
    counted: new Set(),
    backlog: new Set(),
    confirmedSides: new Set(),
  },
  canvas: { positions: new Map(), alpha: 0, center: { x: 0, y: 0 }, scale: 1 },
  selected: null,
  history: [],
  sampleNoticeDismissed: false,
});

describe("KeptGraphs", () => {
  it("gives a graph back until it is dropped", () => {
    const graphs = new KeptGraphs(),
      graph = left("job_1");
    graphs.keep("a", graph);
    expect(graphs.find("a", "job_1")).toBe(graph);
    // React may run an initializer twice.
    expect(graphs.find("a", "job_1")).toBe(graph);
    expect(graphs.find("b", "job_1")).toBeNull();
    graphs.drop("a");
    expect(graphs.find("a", "job_1")).toBeNull();
  });

  it("gives none once a job on the load ended, or while its jobs aren't known", () => {
    const graphs = new KeptGraphs();
    graphs.keep("a", left("job_1"));
    expect(graphs.find("a", "job_1,job_2")).toBeNull();
    expect(graphs.find("a", null)).toBeNull();
    // A load whose jobs are all pruned, or a first one still running.
    graphs.keep("b", left(""));
    expect(graphs.find("b", "")).not.toBeNull();
  });

  it("gives none left too long ago", () => {
    const graphs = new KeptGraphs();
    graphs.keep("a", left(""), 1000);
    expect(graphs.find("a", "", 1000 + KEPT_FOR_MS - 1)).not.toBeNull();
    expect(graphs.find("a", "", 1000 + KEPT_FOR_MS)).toBeNull();
  });

  it("keeps the last graphs left", () => {
    const graphs = new KeptGraphs();
    expect(KEPT_GRAPHS).toBe(2);
    graphs.keep("a", left(""));
    graphs.keep("b", left(""));
    graphs.keep("a", left(""));
    graphs.keep("c", left(""));
    expect(graphs.find("a", "")).not.toBeNull();
    expect(graphs.find("b", "")).toBeNull();
    expect(graphs.find("c", "")).not.toBeNull();
  });
});

describe("restingState", () => {
  it("leaves nothing in flight, and what was read as it was", () => {
    let state = initialExplorerState();
    for (const action of [
      { type: "boot", noAccess: false },
      { type: "overview/loading" },
      { type: "sample/loading" },
      { type: "pending/start", op: "expand:n:1", id: "1" },
      {
        type: "activity/start",
        entry: {
          id: "x",
          title: "Expand",
          request: {} as never,
          at: 0,
          ok: null,
          status: null,
          elapsedMs: null,
        },
      },
    ] as const)
      state = explorerReducer(state, action);
    const store = {
      nodes: new Map([
        [
          "n:1",
          {
            id: "n:1",
            dbId: 1,
            label: "User",
            properties: {},
            omitted: [],
            complete: true,
          },
        ],
      ]),
      edges: new Map(),
    };
    const rest = restingState({
      ...state,
      store,
      degreeStatus: new Map([["n:1", "loading"]]),
      labelPages: {
        User: {
          nextAfter: 1,
          exhausted: false,
          loaded: 1,
          status: "loading",
          total: 5,
        },
      },
    });
    expect(rest.overview.status).toBe("ready");
    expect(rest.sample.status).toBe("ready");
    expect(rest.pending.size).toBe(0);
    expect(rest.degreeStatus.size).toBe(0);
    expect(rest.activity).toEqual([]);
    expect(rest.labelPages.User).toEqual({
      nextAfter: 1,
      exhausted: false,
      loaded: 1,
      status: "idle",
      total: 5,
    });
    expect(rest.store).toBe(store);
  });
});
