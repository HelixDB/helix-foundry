import { describe, expect, it } from "vitest";
import { threadGroups } from "@/web/areas/ontology/ask-model";
import {
  THREADS_POLL_MS,
  founderParams,
  founderSide,
  founderThreads,
  founderView,
  shortAgo,
  threadsPollMs,
} from "@/web/areas/ontology/founder-model";

// Founder's page (src/web/areas/ontology/founder-model.ts): what /ask/:o
// shows from its URL (its main pane and the thread to its side), the links
// that open threads there, and Founder's threads as the sidebar lists them.

const p = (q: string) => new URLSearchParams(q);

describe("what Founder's page shows", () => {
  it("does as its examples say", () => {
    expect(founderView(p("thread=q1&chat=t1"))).toEqual({
      kind: "analyst",
      id: "q1",
    });
    expect(founderView(p("chat=t1&side=t2"))).toEqual({
      kind: "chat",
      id: "t1",
    });
    expect(founderView(p("new=1"))).toEqual({ kind: "new" });
    expect(founderView(p(""))).toEqual({ kind: "new" });
  });

  it("opens an Analyst thread read only before anything else the URL says", () => {
    expect(founderView(p("thread=q1&chat=t1&new=1&side=t2"))).toEqual({
      kind: "analyst",
      id: "q1",
    });
  });

  it("opens the chat the URL names over a new one", () => {
    expect(founderView(p("chat=t9&new=1"))).toEqual({
      kind: "chat",
      id: "t9",
    });
  });

  it("is a new chat without a thread named, never the thread last open", () => {
    // ?new, an entity's ?focus= or ?about=, the load, or a side pane alone.
    for (const q of [
      "new",
      "new=1&about=Globex",
      "focus=Customer%3Acus_1",
      "load=l1",
      "side=t2",
    ])
      expect(founderView(p(q))).toEqual({ kind: "new" });
  });

  it("ignores empty parameters", () => {
    expect(founderView(p("thread=&chat="))).toEqual({ kind: "new" });
    expect(founderView(p("thread=&chat=t1"))).toEqual({
      kind: "chat",
      id: "t1",
    });
  });
});

describe("the thread open to the side", () => {
  it("does as its examples say", () => {
    expect(founderSide(p("chat=t1&side=t2"))).toBe("t2");
    expect(founderSide(p("side=t2"))).toBe("t2");
    expect(founderSide(p("chat=t1&side=t1"))).toBeUndefined();
  });

  it("is none without one, or an empty one", () => {
    expect(founderSide(p("chat=t1"))).toBeUndefined();
    expect(founderSide(p("chat=t1&side="))).toBeUndefined();
  });

  it("stays beside an Analyst thread or a new chat", () => {
    expect(founderSide(p("thread=q1&side=t2"))).toBe("t2");
    expect(founderSide(p("new=1&side=t2"))).toBe("t2");
  });
});

describe("the links that open Founder's threads", () => {
  const q = (from: string, to: Parameters<typeof founderParams>[1]) =>
    String(founderParams(p(from), to));

  it("does as its examples say", () => {
    expect(q("load=l1&chat=t1&side=t2", { chat: "t3" })).toBe(
      "load=l1&side=t2&chat=t3",
    );
    expect(q("chat=t1&side=t2", { chat: "t2" })).toBe("chat=t2");
    expect(q("chat=t1", { side: "t2" })).toBe("chat=t1&side=t2");
    expect(q("chat=t1&side=t2", { side: null })).toBe("chat=t1");
    expect(q("about=Globex&new=1&side=t2", { new: true })).toBe(
      "side=t2&new=1",
    );
  });

  it("replaces whatever named the main pane, keeping the load and the side", () => {
    expect(q("load=l1&thread=q1&side=t2", { chat: "t3" })).toBe(
      "load=l1&side=t2&chat=t3",
    );
    expect(q("chat=t1&focus=Customer%3Acus_1", { thread: "q1" })).toBe(
      "thread=q1",
    );
    expect(q("load=l1&chat=t1", { new: true })).toBe("load=l1&new=1");
  });

  it("opens a thread to the side of anything but itself", () => {
    expect(q("load=l1&new=1", { side: "t2" })).toBe("load=l1&new=1&side=t2");
    expect(q("chat=t1&side=t2", { side: "t3" })).toBe("chat=t1&side=t3");
    // The main pane's own: nothing changes.
    expect(q("chat=t1&side=t2", { side: "t1" })).toBe("chat=t1&side=t2");
  });

  it("closes the side pane when there is none, changing nothing else", () => {
    expect(q("load=l1&chat=t1", { side: null })).toBe("load=l1&chat=t1");
  });

  it("leaves the query it was given alone", () => {
    const from = p("chat=t1&side=t2");
    founderParams(from, { chat: "t3" });
    expect(String(from)).toBe("chat=t1&side=t2");
  });
});

describe("Founder's threads in the sidebar", () => {
  it("does as its example says", () => {
    expect(
      founderThreads([
        {
          id: "t1",
          title: "Unpaid invoices",
          updatedAt: "2026-11-16T09:00:00Z",
          live: true,
        },
        {
          id: "t2",
          createdAt: "2026-11-15T09:00:00Z",
          surface: "FOUNDRY_AGENT_SURFACE_SLACK",
        },
      ]),
    ).toEqual([
      {
        id: "t1",
        title: "Unpaid invoices",
        last: "2026-11-16T09:00:00Z",
        live: true,
        slack: false,
      },
      {
        id: "t2",
        title: "Untitled",
        last: "2026-11-15T09:00:00Z",
        live: false,
        slack: true,
      },
    ]);
    expect(founderThreads(undefined)).toEqual([]);
  });

  it("dates a thread by its last change over its start, and leaves one without either undated", () => {
    expect(
      founderThreads([
        {
          id: "t1",
          title: "",
          createdAt: "2026-11-01T09:00:00Z",
          updatedAt: "2026-11-16T09:00:00Z",
        },
        {
          id: "t2",
          createdAt: null,
          updatedAt: null,
          surface: "FOUNDRY_AGENT_SURFACE_UNSPECIFIED",
        },
      ]),
    ).toEqual([
      {
        id: "t1",
        title: "Untitled",
        last: "2026-11-16T09:00:00Z",
        live: false,
        slack: false,
      },
      { id: "t2", title: "Untitled", last: "", live: false, slack: false },
    ]);
  });

  it("groups by recency as the Analyst's threads are, undated ones last", () => {
    const now = new Date(2026, 10, 16, 15);
    const threads = founderThreads([
      { id: "a", updatedAt: new Date(2026, 10, 16, 9).toISOString() },
      { id: "b", updatedAt: new Date(2026, 10, 10, 9).toISOString() },
      { id: "c", updatedAt: new Date(2026, 9, 1, 9).toISOString() },
      { id: "d" },
    ]);
    const groups = threadGroups(threads, now).map((g) => [
      g.label,
      g.threads.map((t) => t.id),
    ]);
    expect(groups).toEqual([
      ["Today", ["a"]],
      ["Previous 7 days", ["b"]],
      ["Older", ["c", "d"]],
    ]);
  });
});

describe("how often the sidebar reads Founder's threads", () => {
  it("does as its examples say", () => {
    expect(threadsPollMs([{ id: "t1", live: true }])).toBe(2000);
    expect(threadsPollMs([{ id: "t1" }])).toBe(15_000);
    expect(threadsPollMs(undefined)).toBe(15_000);
  });

  it("reads often while any thread is live, and only then", () => {
    expect(
      threadsPollMs([
        { id: "a", live: false },
        { id: "b", live: true },
      ]),
    ).toBe(THREADS_POLL_MS.live);
    expect(threadsPollMs([{ id: "a", live: false }])).toBe(
      THREADS_POLL_MS.idle,
    );
    expect(threadsPollMs([])).toBe(THREADS_POLL_MS.idle);
  });
});

describe("when a thread last changed, as its row says it", () => {
  const now = new Date(2026, 11, 7, 12).getTime();
  const ago = (ms: number) => shortAgo(new Date(now - ms).toISOString(), now);
  const minute = 60_000,
    hour = 60 * minute,
    day = 24 * hour;

  it("does as its examples say", () => {
    expect(shortAgo(new Date(2026, 11, 7, 11, 55).toISOString(), now)).toBe(
      "5m",
    );
    expect(shortAgo(new Date(2026, 11, 7, 10).toISOString(), now)).toBe("2h");
    expect(shortAgo(new Date(2026, 10, 16, 12).toISOString(), now)).toBe("3w");
    expect(shortAgo(new Date(2026, 10, 2, 12).toISOString(), now)).toBe(
      "2 Nov",
    );
    expect(shortAgo(new Date(2025, 10, 25, 12).toISOString(), now)).toBe(
      "25 Nov 2025",
    );
  });

  it("says now under a minute, and for a time ahead of the clock", () => {
    expect(ago(0)).toBe("now");
    expect(ago(59_999)).toBe("now");
    expect(ago(-5 * minute)).toBe("now");
  });

  it("counts whole minutes, hours, days and weeks at each edge", () => {
    expect(ago(minute)).toBe("1m");
    expect(ago(hour - 1)).toBe("59m");
    expect(ago(hour)).toBe("1h");
    expect(ago(day - 1)).toBe("23h");
    expect(ago(day)).toBe("1d");
    expect(ago(7 * day - 1)).toBe("6d");
    expect(ago(7 * day)).toBe("1w");
    expect(ago(28 * day - 1)).toBe("3w");
  });

  it("names the day from four weeks", () => {
    expect(ago(28 * day)).toBe("9 Nov");
  });

  it("says nothing without a time it can read", () => {
    expect(shortAgo("", now)).toBe("");
    expect(shortAgo("yesterday", now)).toBe("");
  });
});
