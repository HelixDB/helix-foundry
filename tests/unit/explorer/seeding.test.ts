import { describe, expect, it, vi } from "vitest";
import { runQuery } from "../../../mock/graph/query";
import { MockGraph, type LoadGraph } from "../../../mock/graph/store";
import type {
  DatabaseQueryResult,
  DynamicQueryRequest,
} from "@/web/areas/explore/database-query";
import {
  buildLabelCountsRequest,
  EXPLORER_LIMITS,
} from "@/web/areas/explore/explorer/lib/queries";
import {
  createRequestLimiter,
  pacingFor,
} from "@/web/areas/explore/explorer/lib/request-limiter";
import {
  candidateShares,
  chooseSeeds,
  connectable,
  edgeCountPlan,
  finishView,
  hubTypes,
  moreRing,
  newSeedingState,
  planRing,
  ringBatches,
  ringSides,
  SEEDING,
  seedView,
  type SeedingIO,
  type VersionLayout,
} from "@/web/areas/explore/explorer/lib/seeding";
import { mergeNode } from "@/web/areas/explore/explorer/lib/graph-store";
import type { SeedProbe } from "@/web/areas/explore/explorer/lib/queries";
import type {
  GraphEdge,
  GraphNode,
} from "@/web/areas/explore/explorer/lib/types";
import type { Scope } from "@/web/areas/explore/load-scope";

// A load's first view (lib/seeding.ts) over the mock database: a
// hub-and-spoke shop where customers place orders of shared products and
// invoices bill customers. The view must come out as one connected graph,
// with no node left alone when it has neighbors, within its budget, inside
// the load, from bounded reads only.

const LAYOUT: VersionLayout = {
  types: ["Customer", "Order", "Product", "Invoice"],
  links: [
    { name: "placed", from: "Customer", to: "Order" },
    { name: "contains", from: "Order", to: "Product" },
    { name: "billed", from: "Invoice", to: "Customer" },
  ],
};
const L1: Scope = { id: "L1" };
/** What a load's counts said its rows hold: every property. */
const EVERYTHING = { keys: null, heavyKeys: [] };
/** Reads its first view with the counts' answer already in. */
const view = (io: SeedingIO, state = newSeedingState(), layout = LAYOUT) =>
  seedView(io, state, {
    scope: L1,
    layout,
    shape: Promise.resolve(EVERYTHING),
  });

/** The shop, written by one load; `customers` hubs with their orders and invoices. */
function shop(g: LoadGraph, customers = 6, ordersEach = 6) {
  const products = Array.from({ length: 10 }, (_, i) =>
    g.addNode("Product", { entity_key: `p${i}`, name: `Product ${i}` }),
  );
  for (let c = 0; c < customers; c++) {
    const customer = g.addNode("Customer", {
      entity_key: `c${c}`,
      name: `Customer ${c}`,
    });
    for (let o = 0; o < ordersEach; o++) {
      const order = g.addNode("Order", { entity_key: `o${c}-${o}` });
      g.addEdge("placed", customer, order);
      g.addEdge("contains", order, products[(c + o) % products.length]!);
      g.addEdge(
        "contains",
        order,
        products[(c * 3 + o + 1) % products.length]!,
      );
      const invoice = g.addNode("Invoice", { entity_key: `i${c}-${o}` });
      g.addEdge("billed", invoice, customer);
    }
  }
}

/** The explorer's side of the seeding, over a mock graph: a canvas and the requests sent. */
function harness(db: MockGraph) {
  const nodes = new Map<string, GraphNode>(),
    edges = new Map<string, GraphEdge>();
  const requests: DynamicQueryRequest[] = [];
  const steps: string[] = [];
  const io: SeedingIO = {
    read: async (_title, request) => {
      requests.push(request);
      const answer = runQuery(db, request);
      expect(answer.status, JSON.stringify(answer.body)).toBe(200);
      return {
        ok: true,
        status: 200,
        contentType: null,
        body: answer.body,
        bytes: 0,
        elapsedMs: 0,
      } satisfies DatabaseQueryResult;
    },
    place: (dots) => {
      steps.push(`place:${dots.length}`);
      for (const n of dots) nodes.set(n.id, n);
    },
    merge: (graph, leave = []) => {
      steps.push("merge");
      const joined = new Set(
        (graph.edges ?? []).flatMap((e) => [e.source, e.target]),
      );
      const gone = new Set(
        leave.map((n) => n.id).filter((id) => !joined.has(id)),
      );
      for (const id of gone) nodes.delete(id);
      const rows = (graph.nodes ?? []).filter((n) => !gone.has(n.id));
      const added = rows.filter((n) => !nodes.has(n.id));
      for (const n of rows) nodes.set(n.id, mergeNode(nodes.get(n.id), n));
      for (const e of graph.edges ?? [])
        if (nodes.has(e.source) && nodes.has(e.target)) edges.set(e.id, e);
      return added;
    },
    probed: () => {},
    onCanvas: () => [...nodes.values()].map((n) => n.dbId),
    failed: (title) => {
      throw new Error(`failed: ${title}`);
    },
  };
  return { io, nodes, edges, requests, steps };
}

/** The canvas's connected components, by node id. */
function components(
  nodes: Map<string, GraphNode>,
  edges: Map<string, GraphEdge>,
) {
  const next = new Map<string, string[]>();
  for (const e of edges.values()) {
    next.set(e.source, [...(next.get(e.source) ?? []), e.target]);
    next.set(e.target, [...(next.get(e.target) ?? []), e.source]);
  }
  const seen = new Set<string>();
  const out: string[][] = [];
  for (const id of nodes.keys()) {
    if (seen.has(id)) continue;
    const part: string[] = [];
    const queue = [id];
    seen.add(id);
    while (queue.length) {
      const at = queue.shift()!;
      part.push(at);
      for (const other of next.get(at) ?? [])
        if (!seen.has(other)) {
          seen.add(other);
          queue.push(other);
        }
    }
    out.push(part);
  }
  return out;
}

const operations = (value: unknown, found: Record<string, unknown>[] = []) => {
  if (Array.isArray(value)) value.forEach((v) => operations(v, found));
  else if (value && typeof value === "object") {
    found.push(value as Record<string, unknown>);
    for (const child of Object.values(value)) operations(child, found);
  }
  return found;
};

/** Nodes a request probes the size of (none for any other read). */
const probedNodes = (request: DynamicQueryRequest) =>
  new Set(JSON.stringify(request).match(/"probe_out_\d+"/g) ?? []).size;

describe("a load's first view", () => {
  it("is one connected graph from the hub types, inside the load and its budget", async () => {
    const db = new MockGraph();
    shop(db.view("L1"));
    // Another load of the same version, and the team's own data.
    shop(db.view("L2"), 2, 2);
    // A customer with no orders or invoices, only Foundry's own evidence
    // about it: nothing a ring around it would show.
    const lonely = db
      .view("L1")
      .addNode("Customer", { entity_key: "c-lonely", name: "Lonely" });
    for (let i = 0; i < 5; i++)
      db.view("L1").addEdge(
        "FOUNDRY_ABOUT",
        db.view("L1").addNode("FoundryEvidence", { row_key: `r${i}` }),
        lonely,
      );
    const note = db.addNode("Note", { text: "call c0" });
    db.addEdge(
      "about",
      note,
      db.view("L1").find("Customer", "entity_key", "c0")!.id,
    );

    const { io, nodes, edges, requests, steps } = harness(db);
    const state = newSeedingState();
    const outcome = await view(io, state);
    expect(outcome).toEqual({ kind: "seeded" });

    // The first dots go on the canvas before anything else lands.
    expect(steps[0]).toMatch(/^place:\d+$/);
    expect(steps.length).toBeGreaterThan(1);

    // The lonely customer isn't a seed: its neighbors are Foundry's.
    expect(
      [...nodes.values()].some((n) => n.properties.entity_key === "c-lonely"),
    ).toBe(false);
    // Inside the load, nothing of the other load's or the team's own.
    for (const n of nodes.values())
      expect(n.properties.foundry_load).toBe("L1");
    expect(nodes.size).toBeLessThanOrEqual(SEEDING.budget);
    expect(nodes.size).toBeGreaterThan(SEEDING.seeds);

    // One component, and no node left alone.
    expect(components(nodes, edges)).toHaveLength(1);
    const touched = new Set(
      [...edges.values()].flatMap((e) => [e.source, e.target]),
    );
    for (const id of nodes.keys()) expect(touched.has(id), id).toBe(true);

    // Every read was bounded and scoped: no whole-graph source, and every
    // label source carries the load.
    for (const request of requests)
      for (const op of operations(request.query)) {
        expect(JSON.stringify(op.nodes ?? op.edges ?? null)).not.toContain(
          '"reference":"all"',
        );
        const source = (op.nodes_where ?? op.edges_where) as
          | { predicate: unknown }
          | undefined;
        if (source)
          expect(JSON.stringify(source.predicate)).toContain(
            '{"eq":{"left":{"property":"foundry_load"},"right":{"constant":{"string":"L1"}}}}',
          );
      }

    // The first dots' rows are read whole once the counts say what they hold.
    for (const n of nodes.values()) expect(n.complete).toBe(true);

    // Connects are planned from counted edges, within the edge budget, and
    // edges are counted only for nodes probed small.
    const connects = requests.filter(
      (r) => r.query_name === "explorer_connect",
    );
    expect(connects.length).toBeGreaterThan(0);
    for (const r of connects) {
      const ids = (r.parameters as { new_ids: number[] }).new_ids;
      const edges = ids.map((id) => state.probes.get(id)?.edges);
      for (const e of edges) expect(e).toBeDefined();
      expect(
        edges.reduce((n, e) => n + (e ? e.out + e.in : 0), 0),
      ).toBeLessThanOrEqual(EXPLORER_LIMITS.connectEdgeBudget);
    }
    const counted = requests.filter(
      (r) => r.query_name === "explorer_edge_count",
    );
    expect(counted.length).toBeGreaterThan(0);
    for (const r of counted)
      for (const [, id] of JSON.stringify(r).matchAll(/"ids":\[(\d+)\]/g))
        expect(state.probes.get(Number(id))).toBeDefined();

    // Sizes are probed a few nodes at a time, the candidates' in one read.
    const [candidates, ...probed] = requests
      .map(probedNodes)
      .filter((n) => n > 0);
    expect(candidates).toBeLessThanOrEqual(SEEDING.candidates);
    expect(probed.length).toBeGreaterThan(0);
    for (const n of probed) expect(n).toBeLessThanOrEqual(SEEDING.probeBatch);

    // Show more reads the next ring, still inside the load.
    const before = nodes.size;
    const ring = await moreRing(
      io,
      state,
      LAYOUT,
      { keys: null, heavyKeys: [] },
      200,
    );
    expect(ring!.length).toBeGreaterThan(0);
    expect(nodes.size).toBe(before + ring!.length);
    for (const n of nodes.values())
      expect(n.properties.foundry_load).toBe("L1");
    expect(components(nodes, edges)).toHaveLength(1);
  });

  it("starts with no seeds when no hub type holds anything, and never reads around a large node", async () => {
    const { io, requests } = harness(new MockGraph());
    expect(await view(io)).toEqual({ kind: "none" });
    expect(requests).toHaveLength(1);
    // A version without types asks nothing.
    expect(await view(io, newSeedingState(), { types: [], links: [] })).toEqual(
      { kind: "none" },
    );
    expect(requests).toHaveLength(1);

    const big: SeedProbe = {
      out: EXPLORER_LIMITS.degreeThreshold + 1,
      in: 0,
      linked: 5,
    };
    const node = (dbId: number, label = "Customer"): GraphNode => ({
      id: `n:${dbId}`,
      dbId,
      label,
      properties: {},
      omitted: [],
      complete: true,
    });
    const probes = new Map<number, SeedProbe>([
      [1, big],
      [2, { out: 3, in: 1, linked: 4, edges: { out: 3, in: 1 } }],
      [3, { out: 0, in: 0, linked: 0, edges: { out: 0, in: 0 } }],
      // Few neighbors, but parallel edges make it large.
      [
        5,
        {
          out: 2,
          in: 0,
          linked: 2,
          edges: { out: EXPLORER_LIMITS.degreeThreshold + 1, in: 0 },
        },
      ],
      // Small, its edges not counted yet.
      [6, { out: 2, in: 0, linked: 2 }],
    ]);
    expect(chooseSeeds([node(1), node(2), node(3), node(4)], probes)).toEqual([
      node(2),
      node(3),
    ]);
    const all = [1, 2, 3, 5, 6].map((id) => node(id));
    expect(
      planRing(all, probes, new Set(), LAYOUT, 8, 100).map((r) => r.dbId),
    ).toEqual([2, 6]);
    expect(connectable(all, probes)).toEqual([2]);
    // The connect budget counts edges, not neighbors.
    expect(connectable([node(2)], probes, 3)).toEqual([]);
    const parallel = new Map<number, SeedProbe>([
      [7, { out: 1, in: 0, linked: 1, edges: { out: 40, in: 0 } }],
    ]);
    expect(connectable([node(7)], parallel, 39)).toEqual([]);
    expect(connectable([node(7)], parallel, 40)).toEqual([7]);
    // Only probed small nodes not counted yet are counted; one with no
    // neighbors needs no request.
    expect(
      edgeCountPlan(
        [...all, node(4), node(6), node(8)],
        new Map([...probes, [8, { out: 0, in: 0, linked: 0 }]]),
      ),
    ).toEqual({ batches: [[6]], empty: [8] });
  });

  it("counts edges in bounded batches", () => {
    const node = (dbId: number): GraphNode => ({
      id: `n:${dbId}`,
      dbId,
      label: "Order",
      properties: {},
      omitted: [],
      complete: true,
    });
    const ids = Array.from({ length: 120 }, (_, i) => i + 1);
    const plan = edgeCountPlan(
      ids.map(node),
      new Map(ids.map((id) => [id, { out: 1, in: 1, linked: 2 }])),
    );
    expect(plan.batches.map((b) => b.length)).toEqual([50, 50, 20]);
    // Neighbors summed stay within the budget, a lone node over it alone.
    const heavy = new Map(
      [1, 2, 3].map((id) => [
        id,
        { out: 1000, in: 1000, linked: 1 } satisfies SeedProbe,
      ]),
    );
    expect(edgeCountPlan([1, 2, 3].map(node), heavy).batches).toEqual([
      [1, 2],
      [3],
    ]);
  });
});

describe("a load's first view when reads go wrong", () => {
  /** The harness, its reads cut off (null) or failed from the nth on. */
  function cut(db: MockGraph, n: number, how: "stale" | "fail") {
    const h = harness(db);
    const failures: string[] = [];
    let calls = 0;
    const read = h.io.read;
    h.io.read = async (title, request) => {
      calls += 1;
      if (calls < n) return read(title, request);
      if (how === "stale") return null;
      return {
        ok: false,
        kind: "database",
        status: 500,
        code: null,
        message: "boom",
        elapsedMs: 0,
      };
    };
    h.io.failed = (title) => failures.push(title);
    return { ...h, failures };
  }
  const shopDb = () => {
    const db = new MockGraph();
    shop(db.view("L1"));
    return db;
  };

  it("stops quietly when a newer boot takes over, at any step", async () => {
    for (let n = 1; n <= 6; n++) {
      const { io } = cut(shopDb(), n, "stale");
      expect(await view(io), `read ${n}`).toEqual({
        kind: "stale",
      });
    }
    // Show more, cut off after its first read.
    const db = shopDb();
    const later = cut(db, 1000, "stale");
    const state = newSeedingState();
    expect(await view(later.io, state)).toEqual({ kind: "seeded" });
    let reads = 0;
    later.io.read = async () => {
      reads += 1;
      return null;
    };
    expect(await moreRing(later.io, state, LAYOUT, EVERYTHING, 100)).toBeNull();
    expect(reads).toBe(1);
  });

  it("fails the first view only when its first read fails; later failures are reported", async () => {
    const first = cut(shopDb(), 1, "fail");
    expect(await view(first.io)).toMatchObject({
      kind: "failed",
      failure: { message: "boom" },
    });
    // The probes failing leaves sizes unknown: no seed is small, so the
    // dots stand alone and nothing is read around them.
    const probes = cut(shopDb(), 2, "fail");
    expect(await view(probes.io)).toEqual({
      kind: "seeded",
    });
    expect(probes.steps).toEqual([`place:${SEEDING.seeds}`, "merge"]);
    expect(probes.nodes.size).toBe(SEEDING.seeds);
    expect(probes.edges.size).toBe(0);
    // A ring failing is reported, and the view keeps what it has.
    const clean = harness(shopDb());
    await view(clean.io);
    const ringAt =
      clean.requests.findIndex((r) => JSON.stringify(r).includes('"ring_')) + 1;
    const ring = cut(shopDb(), ringAt, "fail");
    expect(await view(ring.io)).toEqual({
      kind: "seeded",
    });
    expect(ring.failures[0]).toMatch(/^Load the neighbors of/);
  });

  it("ends as an unbroken one when it was left once its first links were in", async () => {
    const whole = harness(shopDb()),
      wholeState = newSeedingState();
    expect(await view(whole.io, wholeState)).toEqual({ kind: "seeded" });
    // Left at each step after the first ring: probing it, reading the second
    // ring (every batch of it), counting edges, connecting them.
    const linked =
      whole.requests.findIndex((r) => JSON.stringify(r).includes('"ring_')) + 1;
    for (let n = linked + 1; n <= whole.requests.length; n++) {
      const h = cut(shopDb(), n, "stale"),
        state = newSeedingState();
      expect(await view(h.io, state), `read ${n}`).toEqual({ kind: "stale" });
      // Back on the canvas it left, its reads answering again.
      h.io.read = harness(shopDb()).io.read;
      expect(
        await finishView(h.io, state, LAYOUT, EVERYTHING, [
          ...h.nodes.values(),
        ]),
      ).toBe(true);
      expect(new Set(h.nodes.keys())).toEqual(new Set(whole.nodes.keys()));
      for (const id of whole.edges.keys())
        expect(h.edges.has(id), `${id} left at read ${n}`).toBe(true);
      expect(state.frontier.length > 0).toBe(wholeState.frontier.length > 0);
    }
  });

  it("stops probing a ring at a slow batch, and reads around only what it probed", async () => {
    const h = harness(shopDb());
    const read = h.io.read;
    h.io.read = async (title, request) => {
      const result = await read(title, request);
      // Every probe batch runs slow, as one meeting hubs would.
      return result && probedNodes(request) > 0
        ? { ...result, elapsedMs: 2000 }
        : result;
    };
    const state = newSeedingState();
    expect(await view(h.io, state)).toEqual({ kind: "seeded" });
    // One batch for the candidates, one for the first ring.
    expect(h.requests.filter((r) => probedNodes(r) > 0)).toHaveLength(2);
    expect(state.probes.size).toBeLessThanOrEqual(
      SEEDING.candidates + SEEDING.probeBatch,
    );
    // The seeds come from the probed candidates, and only probed nodes
    // were read around.
    for (const id of state.expanded) expect(state.probes.has(id)).toBe(true);
  });

  it("has no seeds when the hub types hold nothing in the load", async () => {
    const db = new MockGraph();
    shop(db.view("L2"));
    const { io } = harness(db);
    expect(await view(io)).toEqual({
      kind: "none",
    });
  });
});

/** A clock that jumps to the next timer once nothing else is left to run. */
function jumpingClock() {
  let now = 0;
  const timers: { at: number; run: () => void }[] = [];
  return {
    now: () => now,
    setTimeout: (run: () => void, ms: number) => {
      timers.push({ at: now + ms, run });
    },
    async until<T>(task: Promise<T>): Promise<T> {
      let done = false;
      void task.finally(() => {
        done = true;
      });
      while (!done) {
        for (let i = 0; i < 50; i += 1) await Promise.resolve();
        if (done) break;
        timers.sort((a, b) => a.at - b.at);
        const next = timers.shift();
        if (!next) throw new Error("nothing left to wait for");
        now = Math.max(now, next.at);
        next.run();
      }
      return task;
    },
  };
}

describe("what the first view waits for", () => {
  const names = {
    explorer_labels: "counts",
    explorer_seed_candidates: "candidates",
    explorer_seed_probe: "probe",
    explorer_ring: "ring",
    explorer_edge_count: "edge counts",
    explorer_connect: "connect",
  } as Record<string, string>;

  /**
   * The Explorer's boot as useExplorerGraph runs it, the counts sent first
   * and the seeding beside them, through the limiter, every answer at once:
   * what is left is what the pacing makes it wait.
   */
  async function boot(limit?: { requestsPerSecond: number; burst: number }) {
    const db = new MockGraph();
    shop(db.view("L1"), 20, 6);
    const h = harness(db),
      clock = jumpingClock(),
      limiter = createRequestLimiter(pacingFor(limit), clock),
      sent: string[] = [],
      at: Record<string, { ms: number; answered: number }> = {};
    let answered = 0;
    const { read, place, merge } = h.io;
    h.io.read = async (title, request) => {
      const release = await limiter.acquire({ automatic: true });
      sent.push(names[request.query_name ?? ""] ?? title);
      const result = await read(title, request);
      answered += 1;
      release?.();
      return result;
    };
    h.io.place = (dots) => {
      at.dots = { ms: clock.now(), answered };
      place(dots);
    };
    h.io.merge = (graph, leave) => {
      const added = merge(graph, leave);
      if (h.edges.size && !at.links) at.links = { ms: clock.now(), answered };
      return added;
    };
    const counts = h.io.read(
      "Count nodes and edges by label",
      buildLabelCountsRequest(
        {
          nodes: [...LAYOUT.types],
          edges: LAYOUT.links.map((l) => l.name),
        },
        { scope: L1, probeRows: 2 },
      ),
    );
    const outcome = await clock.until(
      seedView(h.io, newSeedingState(), {
        scope: L1,
        layout: LAYOUT,
        shape: counts.then(() => EVERYTHING),
      }),
    );
    expect(outcome).toEqual({ kind: "seeded" });
    return { ...h, sent, at };
  }

  it("is the candidates for its dots, and one probe and one ring more for its links", async () => {
    const { sent } = await boot();
    expect(sent.slice(0, 5)).toEqual([
      "counts",
      "candidates",
      "probe",
      "ring",
      "probe",
    ]);
    expect(sent.at(-1)).toBe("connect");
  });

  it("is nothing for its dots at any limit, and 2 s for its links at 1 a second, none at 5", async () => {
    // The nth request waits (n - burst) / rate: links are the 4th.
    expect((await boot({ requestsPerSecond: 1, burst: 2 })).at).toEqual({
      dots: { ms: 0, answered: 2 },
      links: { ms: 2000, answered: 4 },
    });
    expect((await boot()).at.links!.ms).toBe(2000);
    expect((await boot({ requestsPerSecond: 5, burst: 10 })).at).toEqual({
      dots: { ms: 0, answered: 2 },
      links: { ms: 0, answered: 4 },
    });
  });

  it("reads the first dots with only what names them, before the counts are in", async () => {
    const db = new MockGraph();
    shop(db.view("L1"));
    const h = harness(db);
    let counted: (shape: typeof EVERYTHING) => void = () => {};
    const outcome = seedView(h.io, newSeedingState(), {
      scope: L1,
      layout: { ...LAYOUT, nameKeys: { Customer: ["customer_name"] } },
      shape: new Promise((resolve) => {
        counted = resolve;
      }),
    });
    await vi.waitFor(() => expect(h.requests).toHaveLength(2));
    expect(h.steps).toEqual([`place:${SEEDING.seeds}`]);
    const asked = JSON.stringify(h.requests[0]);
    expect(asked).toContain('"customer_name"');
    expect(asked).not.toContain("value_map");
    expect([...h.nodes.values()].every((n) => !n.complete)).toBe(true);
    // The ring waits for what the counts say the rows hold.
    counted(EVERYTHING);
    expect(await outcome).toEqual({ kind: "seeded" });
  });

  it("goes no further once the counts end the boot", async () => {
    const db = new MockGraph();
    shop(db.view("L1"));
    const h = harness(db);
    expect(
      await seedView(h.io, newSeedingState(), {
        scope: L1,
        layout: LAYOUT,
        shape: Promise.resolve(null),
      }),
    ).toEqual({ kind: "stale" });
    expect(h.steps).toEqual([`place:${SEEDING.seeds}`]);
  });
});

describe("the first dots", () => {
  /** Customers without an order first, so the first dots drawn aren't the seeds. */
  function sparse() {
    const db = new MockGraph(),
      g = db.view("L1");
    for (let i = 0; i < 12; i++)
      g.addNode("Customer", { entity_key: `lone${i}`, name: `Lone ${i}` });
    shop(g, 4, 3);
    return db;
  }

  it("leave for the seeds as the first links land, those that stay unmoved in the store", async () => {
    const h = harness(sparse());
    let dots: GraphNode[] = [];
    const { place, merge } = h.io;
    h.io.place = (nodes) => {
      dots = nodes;
      place(nodes);
    };
    const canvases: number[] = [];
    h.io.merge = (graph, leave) => {
      const added = merge(graph, leave);
      canvases.push(h.nodes.size);
      return added;
    };
    expect(await view(h.io)).toEqual({ kind: "seeded" });
    const lone = (n: GraphNode) =>
      String(n.properties.entity_key).startsWith("lone");
    expect(dots.some(lone)).toBe(true);
    // Never an empty canvas on the way, and no dot without a link after it.
    expect(Math.min(...canvases)).toBeGreaterThan(0);
    expect([...h.nodes.values()].some(lone)).toBe(false);
  });

  it("are probed alone when the candidates are too much for one probe", async () => {
    const h = harness(sparse());
    const read = h.io.read;
    h.io.read = async (title, request) =>
      probedNodes(request) > SEEDING.probeBatch
        ? {
            ok: false,
            kind: "database",
            status: 408,
            code: "query_timeout",
            message: "too slow",
            elapsedMs: 30_000,
          }
        : read(title, request);
    expect(await view(h.io)).toEqual({ kind: "seeded" });
    expect(h.edges.size).toBeGreaterThan(0);
  });

  it("stay, saying what they lack, when the first ring fails", async () => {
    const h = harness(sparse());
    h.io.failed = () => {};
    const read = h.io.read;
    h.io.read = async (title, request) =>
      request.query_name === "explorer_ring"
        ? {
            ok: false,
            kind: "database",
            status: 500,
            code: null,
            message: "boom",
            elapsedMs: 0,
          }
        : read(title, request);
    const state = newSeedingState();
    expect(
      await seedView(h.io, state, {
        scope: L1,
        layout: LAYOUT,
        shape: Promise.resolve({
          keys: ["name", "entity_key", "tier"],
          heavyKeys: ["bio"],
        }),
      }),
    ).toEqual({ kind: "seeded" });
    const seeds = [...h.nodes.values()];
    expect(seeds.length).toBeGreaterThan(0);
    for (const n of seeds)
      expect(n.omitted).toEqual(expect.arrayContaining(["tier", "bio"]));
    // "Show more" can still read around those with links.
    expect(state.frontier.length).toBeGreaterThan(0);
  });
});

describe("planning", () => {
  it("ranks hub types by link ends and splits the candidates over them", () => {
    expect(hubTypes(LAYOUT)).toEqual([
      "Customer",
      "Order",
      "Invoice",
      "Product",
    ]);
    expect(candidateShares(LAYOUT)).toEqual([
      { type: "Customer", take: 16 },
      { type: "Order", take: 16 },
      { type: "Invoice", take: 16 },
    ]);
    expect(candidateShares({ types: ["A"], links: [] })).toEqual([
      { type: "A", take: 48 },
    ]);
    expect(candidateShares({ types: [], links: [] })).toEqual([]);
  });

  it("spreads a node's neighbors over its links, at least one each", () => {
    expect(ringSides(LAYOUT, "Customer", 8)).toEqual([
      { label: "placed", side: "out", take: 4 },
      { label: "billed", side: "in", take: 4 },
    ]);
    expect(ringSides(LAYOUT, "Order", 3)).toEqual([
      { label: "placed", side: "in", take: 2 },
      { label: "contains", side: "out", take: 2 },
    ]);
    expect(ringSides(LAYOUT, "Nope", 8)).toEqual([]);
  });

  it("takes seeds in turn from each type, the best connected first", () => {
    const node = (dbId: number, label: string): GraphNode => ({
      id: `n:${dbId}`,
      dbId,
      label,
      properties: {},
      omitted: [],
      complete: true,
    });
    const probes = new Map<number, SeedProbe>([
      [1, { out: 1, in: 0, linked: 1 }],
      [2, { out: 5, in: 0, linked: 5 }],
      [3, { out: 2, in: 0, linked: 2 }],
      [4, { out: 9, in: 0, linked: 9 }],
    ]);
    const seeds = chooseSeeds(
      [node(1, "A"), node(2, "A"), node(3, "B"), node(4, "B")],
      probes,
      3,
    );
    expect(seeds.map((n) => n.dbId)).toEqual([2, 4, 1]);
  });

  it("splits a ring's reads by the neighbors they look up", () => {
    const probes = new Map<number, SeedProbe>(
      [1, 2, 3, 4].map((id) => [id, { out: 0, in: 0, linked: 2000 }]),
    );
    probes.set(5, { out: 0, in: 0, linked: 9000 });
    const ring = [1, 2, 3, 4, 5].map((dbId) => ({ dbId }));
    expect(ringBatches(ring, probes).map((b) => b.map((n) => n.dbId))).toEqual([
      [1, 2],
      [3, 4],
      [5],
    ]);
    const many = Array.from({ length: 120 }, (_, i) => ({ dbId: i + 100 }));
    expect(ringBatches(many, probes).map((b) => b.length)).toEqual([100, 20]);
    expect(ringBatches([], probes)).toEqual([]);
  });

  it("stops a ring at its budget", () => {
    const node = (dbId: number): GraphNode => ({
      id: `n:${dbId}`,
      dbId,
      label: "Customer",
      properties: {},
      omitted: [],
      complete: true,
    });
    const probes = new Map<number, SeedProbe>(
      [1, 2, 3].map((id) => [
        id,
        { out: 10, in: 10, linked: 20, edges: { out: 10, in: 10 } },
      ]),
    );
    // Each customer adds up to 8 (4 per link): two fit in 16.
    expect(
      planRing(
        [node(1), node(2), node(3)],
        probes,
        new Set([3]),
        LAYOUT,
        8,
        16,
      ).map((r) => r.dbId),
    ).toEqual([1, 2]);
  });
});
