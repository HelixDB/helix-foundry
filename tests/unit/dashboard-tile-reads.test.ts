import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/web/api";
import { ReadFailed } from "@/web/areas/explore/database-query";
import { readGraph } from "@/web/areas/explore/graph-read";
import { OUT_OF_TIME } from "@/web/areas/dashboards/model";
import { dashboardQueries } from "@/web/areas/dashboards/queries";
import {
  TileFailed,
  readTile,
  tileFailure,
} from "@/web/areas/dashboards/tile-reads";

// A dashboard's tile reads (src/web/areas/dashboards/tile-reads.ts): tiles
// asked for together share a few requests, each answered as its own request
// lands; one its request ran out of time (or of its rules' work) for is asked
// for once more, alone, one at a time and only while its load's keep up; a refusal is an answer, a failure that may pass isn't;
// a request no tile wants any more is dropped.

vi.mock("@/web/areas/explore/graph-read", () => ({ readGraph: vi.fn() }));
const sent = vi.mocked(readGraph);

const drawn = (count: number) => ({
  ok: true as const,
  value: { kind: "query", result: { kind: "count", count } },
});
const outOfTime = {
  ok: false as const,
  error: {
    code: "budget" as const,
    message: "the evaluation ran past its deadline",
    limit: 5000,
  },
};
const invalid = {
  ok: false as const,
  error: { code: "invalid" as const, message: "`Nope` is not a type" },
};
const query = (n: number) => ({
  start: { type: `T${n}` },
  return: { count: {} },
});
const ask = (
  n: number,
  {
    loadId = "load_1",
    ontologyId = "ont_1",
    signal = new AbortController().signal,
  } = {},
) => readTile({ ws: "ws_1", ontologyId, loadId, query: query(n), signal });
/** The types each request asked for, in the order the requests went. */
const requests = () =>
  sent.mock.calls.map(([, , , reads]) =>
    reads.map((r) => ("query" in r ? r.query.start.type : "")),
  );

/** Requests answered by hand, each as the test says. */
function byHand() {
  const open: {
    answer: (outcomes: unknown[]) => void;
    fail: (e: unknown) => void;
    signal: AbortSignal;
  }[] = [];
  sent.mockImplementation(
    (_ws, _o, _l, _reads, options) =>
      new Promise((resolve, reject) => {
        open.push({
          answer: resolve as never,
          fail: reject,
          signal: options!.signal!,
        });
      }),
  );
  return open;
}
const turn = () => new Promise((r) => setTimeout(r, 5));

// In braces: a function returned from beforeEach is run as its cleanup.
beforeEach(() => {
  sent.mockReset();
});

describe("readTile", () => {
  it("shares requests in order, each tile answered as its own lands", async () => {
    const open = byHand();
    const tiles = [1, 2, 3, 4, 5, 6].map((n) => ask(n));
    let first = 0;
    void tiles[0]!.then(() => (first += 1));
    await turn();
    expect(requests()).toEqual([
      ["T1", "T2", "T3", "T4"],
      ["T5", "T6"],
    ]);
    // The second lands first: its tiles draw while the first is out.
    open[1]!.answer([drawn(5), drawn(6)]);
    expect(await tiles[5]).toMatchObject({
      kind: "drawn",
      output: { count: 6 },
    });
    expect(first).toBe(0);
    open[0]!.answer([drawn(1), drawn(2), drawn(3), drawn(4)]);
    expect(await Promise.all(tiles)).toMatchObject(
      [1, 2, 3, 4, 5, 6].map((count) => ({ output: { kind: "count", count } })),
    );
  });

  it("asks once more, alone, for a tile its request ran out of time for", async () => {
    sent.mockResolvedValueOnce([drawn(1), outOfTime, outOfTime]);
    sent.mockResolvedValueOnce([drawn(3)]);
    sent.mockResolvedValueOnce([outOfTime]);
    const [one, two, three] = await Promise.allSettled([
      ask(1),
      ask(2),
      ask(3),
    ]);
    // The one that used the time up goes after the one it left none for.
    expect(requests()).toEqual([["T1", "T2", "T3"], ["T3"], ["T2"]]);
    expect(one).toMatchObject({ status: "fulfilled" });
    expect(three).toMatchObject({ value: { output: { count: 3 } } });
    // Never in a loop: out of time again, it fails.
    expect(two).toMatchObject({ reason: { failure: { code: "time" } } });
  });

  it("asks each tile alone, once, when the whole request ran out of time", async () => {
    const late = new ApiError("the reads took too long", 504);
    sent.mockRejectedValueOnce(late);
    sent.mockResolvedValueOnce([drawn(2)]);
    sent.mockRejectedValueOnce(late);
    const [one, two] = await Promise.allSettled([ask(1), ask(2)]);
    expect(requests()).toEqual([["T1", "T2"], ["T2"], ["T1"]]);
    expect(two).toMatchObject({ value: { output: { count: 2 } } });
    // In the page's words, not the reader's.
    expect(one).toMatchObject({ reason: { message: "it ran out of time." } });
  });

  it("asks for tiles alone one at a time, leaving the workspace's other slots", async () => {
    const open = byHand();
    const reads = [1, 2, 3, 4].map((n) => ask(n));
    await turn();
    open[0]!.answer([outOfTime, outOfTime, outOfTime, outOfTime]);
    for (const [i, n] of [2, 3, 4, 1].entries()) {
      await turn();
      expect(requests().slice(1)).toEqual(
        [["T2"], ["T3"], ["T4"], ["T1"]].slice(0, i + 1),
      );
      open[i + 1]!.answer([drawn(n)]);
    }
    expect(await Promise.all(reads)).toMatchObject(
      [1, 2, 3, 4].map((count) => ({ output: { count } })),
    );
  });

  it("stops asking for a slow load's tiles once two in a row ran out alone", async () => {
    // Every read of load_1 runs out of time; load_2 only within a request.
    sent.mockImplementation(async (_ws, _o, loadId, reads) =>
      reads.map(() =>
        loadId === "load_2" && reads.length === 1 ? drawn(1) : outOfTime,
      ),
    );
    const slow = Array.from({ length: 20 }, (_, n) => ask(n));
    const other = [
      ask(20, { loadId: "load_2" }),
      ask(21, { loadId: "load_2" }),
    ];
    const failed = await Promise.allSettled(slow);
    expect(failed.map((r) => r.status === "rejected" && r.reason)).toEqual(
      slow.map(() => new TileFailed(OUT_OF_TIME)),
    );
    expect(await Promise.all(other)).toMatchObject([
      { kind: "drawn" },
      { kind: "drawn" },
    ]);
    const alone = sent.mock.calls.filter(([, , , reads]) => reads.length === 1);
    expect(alone.map(([, , loadId]) => loadId).sort()).toEqual([
      "load_1",
      "load_1",
      "load_2",
      "load_2",
    ]);
    // Its own Retry asks again, afresh.
    sent.mockReset();
    sent.mockResolvedValueOnce([drawn(0)]);
    expect(await ask(0)).toMatchObject({ kind: "drawn" });
  });

  it("goes on past slow tiles that aren't in a row", async () => {
    const slow = new Set(["T2", "T5"]);
    sent.mockImplementation(async (_ws, _o, _l, reads) => {
      const types = reads.map((r) => ("query" in r ? r.query.start.type! : ""));
      const at = types.findIndex((t) => slow.has(t));
      return types.map((_, i) => (at < 0 || i < at ? drawn(i) : outOfTime));
    });
    const tiles = [1, 2, 3, 4, 5, 6, 7, 8].map((n) => ask(n));
    expect((await Promise.allSettled(tiles)).map((r) => r.status)).toEqual(
      [1, 2, 3, 4, 5, 6, 7, 8].map((n) =>
        slow.has(`T${n}`) ? "rejected" : "fulfilled",
      ),
    );
  });

  it("leaves the turn of a tile no longer wanted to the next", async () => {
    const open = byHand();
    const left = new AbortController();
    const reads = Promise.allSettled([
      ask(1, { signal: left.signal }),
      ask(2, { signal: left.signal }),
      ask(3),
    ]);
    await turn();
    open[0]!.answer([outOfTime, outOfTime, outOfTime]);
    await turn();
    expect(requests().slice(1)).toEqual([["T2"]]);
    left.abort();
    expect(open[1]!.signal.aborted).toBe(true);
    open[1]!.fail(new DOMException("x", "AbortError"));
    await turn();
    expect(requests().slice(1)).toEqual([["T2"], ["T3"]]);
    open[2]!.answer([drawn(3)]);
    expect((await reads).map((r) => r.status)).toEqual([
      "rejected",
      "rejected",
      "fulfilled",
    ]);
  });

  it("asks alone for a tile whose request's rules had no work left, and refuses it when alone", async () => {
    const spent = {
      ok: false as const,
      error: {
        code: "budget" as const,
        message: "the evaluation needs more than 2000000 rule instances",
        limit: 2_000_000,
      },
    };
    sent.mockResolvedValueOnce([drawn(1), spent, spent]);
    sent.mockResolvedValueOnce([drawn(2)]);
    sent.mockResolvedValueOnce([spent]);
    expect(await Promise.all([ask(1), ask(2), ask(3)])).toMatchObject([
      { kind: "drawn" },
      { kind: "drawn", output: { count: 2 } },
      { kind: "refused", message: spent.error.message },
    ]);
    expect(requests()).toEqual([["T1", "T2", "T3"], ["T2"], ["T3"]]);
    sent.mockClear();
    sent.mockResolvedValueOnce([spent]);
    expect(await ask(3)).toMatchObject({ kind: "refused" });
    expect(sent).toHaveBeenCalledTimes(1);
  });

  it("answers a refusal, asked once, and fails with its request when that may pass", async () => {
    sent.mockResolvedValueOnce([drawn(1), invalid]);
    expect(await Promise.all([ask(1), ask(2)])).toMatchObject([
      { kind: "drawn" },
      { kind: "refused", message: invalid.error.message },
    ]);
    expect(sent).toHaveBeenCalledTimes(1);

    sent.mockRejectedValueOnce(new ApiError("permission denied", 403));
    expect(await ask(1)).toEqual({
      kind: "refused",
      message: "Permission denied.",
    });

    const down = new ApiError("the graph reader failed; try again", 503);
    sent.mockRejectedValueOnce(down);
    const both = await Promise.allSettled([ask(1), ask(2)]);
    expect(both.map((r) => r.status === "rejected" && r.reason)).toEqual([
      down,
      down,
    ]);
  });

  it("drops a request once none of its tiles is wanted, and never sends a tile already left", async () => {
    const open = byHand();
    const a = new AbortController(),
      b = new AbortController(),
      left = new AbortController();
    const reads = [
      ask(1, { signal: a.signal }),
      ask(2, { signal: b.signal }),
      ask(3, { signal: left.signal }),
    ];
    left.abort();
    await turn();
    expect(requests()).toEqual([["T1", "T2"]]);
    a.abort();
    expect(open[0]!.signal.aborted).toBe(false);
    b.abort();
    expect(open[0]!.signal.aborted).toBe(true);
    open[0]!.fail(new DOMException("x", "AbortError"));
    expect(
      (await Promise.allSettled(reads.slice(0, 2))).map((r) => r.status),
    ).toEqual(["rejected", "rejected"]);
  });

  it("leaves one of the workspace's four slots, over any number of ontologies", async () => {
    const open = byHand();
    const reads = [1, 2, 3, 4].map((n) => ask(n, { ontologyId: `ont_${n}` }));
    await turn();
    expect(requests()).toEqual([["T1"], ["T2"], ["T3"]]);
    open[1]!.answer([drawn(2)]);
    await turn();
    expect(requests()).toEqual([["T1"], ["T2"], ["T3"], ["T4"]]);
    [0, 2, 3].forEach((i) => open[i]!.answer([drawn(i)]));
    await Promise.all(reads);
  });
});

describe("dashboardQueries.tile", () => {
  const read = (held: string) =>
    dashboardQueries.tile(
      "ws_1",
      {
        id: "t1",
        title: "T",
        ontology_id: "ont_1",
        load: { kind: "current" },
        query: query(1),
        visual: {},
      },
      "load_1",
      held,
    );
  it("keeps a full reader's answers for an hour, and a grantee's only while fresh", () => {
    expect(read("").gcTime).toBe(3_600_000);
    expect(read("{}").gcTime).toBe(read("{}").staleTime);
    expect(read("{}").queryKey).not.toEqual(read("").queryKey);
  });
});

describe("tileFailure", () => {
  const failed = (
    code: "time" | "work" | "budget" | "invalid" | "not_visible",
  ) => tileFailure(new TileFailed({ kind: "failed", code, message: "why" }));
  it("offers another read only where it may work", () => {
    expect(failed("time")).toEqual({ message: "why", transient: true });
    for (const code of ["work", "budget", "invalid", "not_visible"] as const)
      expect(failed(code).transient).toBe(false);
    const status = (s: number) => tileFailure(new ApiError("m", s)).transient;
    expect([400, 403, 404].map(status)).toEqual([false, false, false]);
    expect([408, 429, 500, 503].map(status)).toEqual([true, true, true, true]);
    expect(tileFailure(new TypeError("Failed to fetch"))).toEqual({
      message:
        "Couldn’t reach Helix Foundry. Check your connection and try again.",
      transient: true,
    });
  });
  it("takes a paused database for a refusal and a starting one for a wait", () => {
    const db = (kind: "disabled" | "starting") =>
      tileFailure(new ReadFailed({ kind, message: "m" } as never)).transient;
    expect(db("disabled")).toBe(false);
    expect(db("starting")).toBe(true);
  });
});
