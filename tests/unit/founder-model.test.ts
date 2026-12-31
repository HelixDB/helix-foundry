import { describe, expect, it } from "vitest";
import {
  CHAT_MIN_WIDTH,
  SIDE_SHARE_DEFAULT,
  THREADS_POLL_MS,
  founderParams,
  founderSide,
  founderThreads,
  founderView,
  sideShareBounds,
  storedSideShare,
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
        mail: false,
      },
      {
        id: "t2",
        title: "Untitled",
        last: "2026-11-15T09:00:00Z",
        live: false,
        slack: true,
        mail: false,
      },
    ]);
    expect(founderThreads(undefined)).toEqual([]);
  });

  it("says which read its person's Gmail", () => {
    expect(
      founderThreads([
        { id: "t1", deletesAt: "2027-01-25T12:00:00Z" },
        { id: "t2", deletesAt: null },
      ]).map((t) => t.mail),
    ).toEqual([true, false]);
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
        mail: false,
      },
      {
        id: "t2",
        title: "Untitled",
        last: "",
        live: false,
        slack: false,
        mail: false,
      },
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

describe("the side chat's share of the two", () => {
  it("leaves each chat its least width", () => {
    expect(sideShareBounds(1000)).toEqual([36, 64]);
    const [lo, hi] = sideShareBounds(900);
    expect((lo / 100) * 900).toBeCloseTo(CHAT_MIN_WIDTH, 0);
    expect(((100 - hi) / 100) * 900).toBeCloseTo(CHAT_MIN_WIDTH, 0);
  });

  it("is half each with no room for both, or nothing measured", () => {
    expect(sideShareBounds(700)).toEqual([50, 50]);
    expect(sideShareBounds(0)).toEqual([50, 50]);
  });

  it("reads what this browser kept, between 10 and 90, else half", () => {
    expect(storedSideShare("")).toBe(SIDE_SHARE_DEFAULT);
    expect(storedSideShare("62.5")).toBe(62.5);
    expect(storedSideShare("3")).toBe(10);
    expect(storedSideShare("400")).toBe(90);
    for (const bad of [" ", "half", "50%", "NaN"])
      expect(storedSideShare(bad)).toBe(SIDE_SHARE_DEFAULT);
  });
});
