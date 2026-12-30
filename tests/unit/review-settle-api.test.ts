import { QueryClient } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { FoundryReviewDecision } from "@/shared/wfe";
import { ApiError, api } from "@/web/api";
import * as reviews from "@/web/areas/reviews/api";
import { APPLY_POLL_MS, type Settle } from "@/web/areas/reviews/model";
vi.mock("@/web/api", async (original) => ({
  ...(await original<typeof import("@/web/api")>()),
  api: vi.fn(),
}));
const call = vi.mocked(api);
beforeEach(() => call.mockReset());
/** The decisions of ws's ontology o, read with `client`'s cache. */
const read = (client = new QueryClient()) =>
  reviews.reviewQueries.list("ws", "o").queryFn({ client });
describe("review API boundary", () => {
  it("encodes every path segment and sends only the resolve choice", async () => {
    const body = { decision: { resolve: { entityKey: "customer" } } };
    await reviews.settleReview("ws /", "o ?", "review/#", body);
    expect(call).toHaveBeenCalledWith(
      "/v1/workspaces/ws%20%2F/foundry/ontologies/o%20%3F/reviews/review%2F%23:settle",
      body,
    );
  });
  it("keeps false as a property choice and uses DELETE for removal", async () => {
    await reviews.settleReview("ws", "o", "review", {
      decision: { prop: { boolean: false } },
    });
    expect(call).toHaveBeenLastCalledWith(
      "/v1/workspaces/ws/foundry/ontologies/o/reviews/review:settle",
      { decision: { prop: { boolean: false } } },
    );
    await reviews.deleteReviewDecision("ws", "o", "id /#");
    expect(call).toHaveBeenLastCalledWith(
      "/v1/workspaces/ws/foundry/ontologies/o/review-decisions/id%20%2F%23",
      undefined,
      "DELETE",
    );
  });
  it("reads every page using the opaque last-decision token", async () => {
    call
      .mockResolvedValueOnce({
        decisions: [{ id: "one" }],
        nextPageToken: "one /#",
      })
      .mockResolvedValueOnce({ decisions: [{ id: "two" }] });
    const q = reviews.reviewQueries.list("ws", "o");
    expect(q.queryKey).toEqual(["ws", "ontology", "o", "review-decisions"]);
    expect(await read()).toEqual([{ id: "one" }, { id: "two" }]);
    // Each page asks for the current load's withdraws: a client that
    // doesn't gets none (contract 4.16.0).
    expect(call).toHaveBeenNthCalledWith(
      1,
      "/v1/workspaces/ws/foundry/ontologies/o/review-decisions?includeWithdraws=true",
    );
    expect(call).toHaveBeenNthCalledWith(
      2,
      "/v1/workspaces/ws/foundry/ontologies/o/review-decisions?includeWithdraws=true&pageToken=one%20%2F%23",
    );
  });
  it("stops when a page token comes back, instead of reading forever", async () => {
    call.mockResolvedValue({
      decisions: [{ id: "one" }],
      nextPageToken: "one",
    });
    await expect(read()).rejects.toThrow("Decisions repeated a page.");
    expect(call).toHaveBeenCalledTimes(2);
  });
  it("handles an omitted empty list and propagates failed reads", async () => {
    call.mockResolvedValueOnce({});
    expect(await read()).toEqual([]);
    call.mockRejectedValueOnce(new Error("unavailable"));
    await expect(read()).rejects.toThrow("unavailable");
  });
});

describe("batch settle", () => {
  const item = {
    reviewId: "r /",
    decision: { release: { statementHash: "h" } },
  };
  it("posts the batch and answers its results in order", async () => {
    call.mockResolvedValueOnce({
      results: [
        { reviewId: "r /", decision: { id: "d1" } },
        {
          reviewId: "s",
          refused: {
            reason: "FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_DECIDED",
            message: "m",
          },
        },
      ],
    });
    const body = {
      loadId: "L",
      items: [item, { ...item, reviewId: "s" }],
      expectOpen: true,
    };
    const out = await reviews.settleReviews("ws /", "o", body);
    expect(call).toHaveBeenCalledWith(
      "/v1/workspaces/ws%20%2F/foundry/ontologies/o/reviews:batchSettle",
      body,
    );
    expect(out.map((r) => r.reviewId)).toEqual(["r /", "s"]);
  });
  it("refuses an answer of another length", async () => {
    call.mockResolvedValueOnce({});
    await expect(
      reviews.settleReviews("ws", "o", { loadId: "L", items: [item] }),
    ).rejects.toThrow("other reviews");
  });
  it("reads a refusal by its reason alone", () => {
    for (const r of [
      "STALE",
      "DECIDED",
      "FULL",
      "NOT_FOUND",
      "INVALID",
    ] as const)
      expect(
        reviews.refusalReason({
          reason: `FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_${r}`,
          message: "x",
        }),
      ).toBe(r);
    expect(
      reviews.refusalReason({
        reason: "FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_UNSPECIFIED",
      }),
    ).toBe("INVALID");
    expect(reviews.refusalReason(undefined)).toBe("INVALID");
  });
});

describe("a settle whose answer never came", () => {
  const held = (n: number): Extract<Settle, { kind: "release" }> => ({
    kind: "release",
    reviewId: `r${n}`,
    docId: "doc",
    claimKey: `claim${n}`,
    section: 0,
    start: n,
    end: n + 1,
    link: "signed_with",
    statement: {
      subject: { type: "Contract", name: "A" },
      object: { type: "Customer", name: "B" },
      props: {},
    },
    stored: "{}",
    hash: `hash${n}`,
    named: true,
  });
  const saved = (n: number, by = "me", hash = `hash${n}`) =>
    ({
      id: `d${n}`,
      kind: "release",
      type: "",
      docId: "doc",
      claimKey: `claim${n}`,
      claimSection: 0,
      claimStart: n,
      claimEnd: n + 1,
      statementHash: hash,
      decidedByUserId: by,
    }) as FoundryReviewDecision;
  const approve = (n: number) => ({
    settle: held(n),
    decision: { release: { statementHash: `hash${n}` } },
  });
  const settle = (...ns: number[]) =>
    reviews.settleAndRead("ws", "o", "me", {
      loadId: "L",
      items: ns.map(approve),
      expectOpen: true,
    });
  const lost = new TypeError("Failed to fetch");
  const refused = (reason: "STALE" | "NOT_FOUND" | "DECIDED" | "INVALID") => ({
    reviewId: "r1",
    refused: {
      reason: `FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_${reason}` as const,
      message: "no",
    },
  });

  it("reads what was saved: the person's own choice is saved, the rest are lost", async () => {
    call
      .mockRejectedValueOnce(lost)
      .mockResolvedValueOnce({ decisions: [saved(1)], nextPageToken: "d1" })
      // Another person's, and the person's own of what the claim said before.
      .mockResolvedValueOnce({
        decisions: [saved(2, "them"), saved(3, "me", "before")],
      });
    expect(await settle(1, 2, 3)).toEqual([
      { decision: saved(1) },
      { lost },
      { lost },
    ]);
    // The settle carries what the backend reads alone.
    expect(call).toHaveBeenNthCalledWith(
      1,
      "/v1/workspaces/ws/foundry/ontologies/o/reviews:batchSettle",
      {
        loadId: "L",
        expectOpen: true,
        items: [1, 2, 3].map((n) => ({
          reviewId: `r${n}`,
          decision: { release: { statementHash: `hash${n}` } },
        })),
      },
    );
  });
  it("reads it for a server's error too, and an answer it can't read", async () => {
    for (const failed of [new ApiError("Request failed", 502), undefined]) {
      if (failed) call.mockRejectedValueOnce(failed);
      else call.mockResolvedValueOnce({ results: [] });
      call.mockResolvedValueOnce({ decisions: [saved(1)] });
      expect(await settle(1)).toEqual([{ decision: saved(1) }]);
    }
  });
  it("says it is lost when the read fails as well", async () => {
    call
      .mockRejectedValueOnce(lost)
      .mockRejectedValueOnce(new Error("offline"));
    expect(await settle(1)).toEqual([{ lost }]);
  });
  it("throws what the API refused whole, reading nothing", async () => {
    const e = new ApiError("another load became current", 400, 9);
    call.mockRejectedValueOnce(e);
    await expect(settle(1)).rejects.toBe(e);
    expect(call).toHaveBeenCalledTimes(1);
  });
  it("takes a choice made again as saved when its review has left the load, as the load wrote it", async () => {
    for (const reason of ["NOT_FOUND", "STALE"] as const) {
      call
        .mockResolvedValueOnce({ results: [refused(reason)] })
        .mockResolvedValueOnce({ decisions: [saved(1)] });
      expect(await settle(1)).toEqual([{ decision: saved(1) }]);
      call
        .mockResolvedValueOnce({ results: [refused(reason)] })
        .mockResolvedValueOnce({ decisions: [] });
      expect(await settle(1)).toEqual([{ refused: refused(reason).refused }]);
    }
  });
  it("reads nothing for a choice saved, or refused for what it is", async () => {
    for (const r of [
      { reviewId: "r1", decision: saved(1) },
      refused("DECIDED"),
      refused("INVALID"),
    ]) {
      call.mockReset().mockResolvedValueOnce({ results: [r] });
      const [answer] = await settle(1);
      expect(answer).toEqual(
        "decision" in r ? { decision: r.decision } : { refused: r.refused },
      );
      expect(call).toHaveBeenCalledTimes(1);
    }
  });
});

describe("an approval waiting for its job", () => {
  const key = ["ws", "ontology", "o", "review-decisions"];
  const pending = { id: "a", applied: { status: "pending" } },
    written = { id: "a", applied: { status: "written" } };

  it("has the decisions read again every two seconds, and only while it waits", () => {
    const { refetchInterval } = reviews.reviewQueries.list("ws", "o");
    expect(refetchInterval({ state: { data: [pending] } } as never)).toBe(
      APPLY_POLL_MS,
    );
    expect(APPLY_POLL_MS).toBe(2000);
    expect(refetchInterval({ state: { data: [written] } } as never)).toBe(
      false,
    );
    expect(refetchInterval({ state: {} } as never)).toBe(false);
  });

  it("never has them read again for one nothing is coming for", () => {
    const { refetchInterval } = reviews.reviewQueries.list("ws", "o");
    for (const applied of [
      // Its job failed before saying what became of it.
      { status: "unconfirmed", reason: "job_failed" },
      { status: "refused", reason: "document_unread" },
      { status: "missed" },
      // The load read it as it was created.
      { status: "" },
      // The current load's list doesn't hold it: its document isn't read there.
      undefined,
    ])
      expect(
        refetchInterval({ state: { data: [{ id: "a", applied }] } } as never),
      ).toBe(false);
  });

  it("reads less often the longer one waits, and quickly again when another begins to", async () => {
    vi.useFakeTimers();
    try {
      vi.setSystemTime(new Date("2026-11-11T10:00:00Z"));
      const client = new QueryClient();
      const { refetchInterval } = reviews.reviewQueries.list("ws", "o");
      const every = () =>
        refetchInterval({ state: { data: client.getQueryData(key) } } as never);
      const reads = async (decisions: unknown[]) => {
        call.mockResolvedValueOnce({ decisions });
        client.setQueryData(key, await read(client));
      };
      vi.spyOn(client, "invalidateQueries").mockResolvedValue();
      await reads([pending]);
      expect(every()).toBe(2000);
      vi.advanceTimersByTime(29_000);
      await reads([pending]);
      expect(every()).toBe(2000);
      // Behind another job: half a minute on, every ten seconds.
      vi.advanceTimersByTime(2_000);
      await reads([pending]);
      expect(every()).toBe(10_000);
      // Five minutes on, once a minute, for as long as it waits.
      vi.advanceTimersByTime(5 * 60_000);
      await reads([pending]);
      expect(every()).toBe(60_000);
      vi.advanceTimersByTime(3 * 60 * 60_000);
      await reads([pending]);
      expect(every()).toBe(60_000);
      // Another approval lands: its job is seconds away.
      await reads([pending, { id: "b", applied: { status: "pending" } }]);
      expect(every()).toBe(2000);
      // None waits: nothing is read again, and the next wait starts afresh.
      await reads([written]);
      expect(every()).toBe(false);
      vi.advanceTimersByTime(60 * 60_000);
      await reads([pending]);
      expect(every()).toBe(2000);
      // Another ontology's wait is its own.
      expect(
        reviews.reviewQueries
          .list("ws", "other")
          .refetchInterval({ state: { data: [pending] } } as never),
      ).toBe(2000);
    } finally {
      vi.useRealTimers();
    }
  });

  it("has every read of the ontology made again once it is applied, but this one", async () => {
    const client = new QueryClient();
    client.setQueryData(key, [pending, { id: "b" }]);
    const invalidate = vi
      .spyOn(client, "invalidateQueries")
      .mockResolvedValue();
    call.mockResolvedValueOnce({ decisions: [written, { id: "b" }] });
    expect(await read(client)).toEqual([written, { id: "b" }]);
    expect(invalidate).toHaveBeenCalledTimes(1);
    const filter = invalidate.mock.calls[0]![0]!;
    expect(filter.queryKey).toEqual(["ws", "ontology", "o"]);
    const matches = (queryKey: unknown[]) =>
      filter.predicate!({ queryKey } as never);
    expect(matches(key)).toBe(false);
    expect(matches(["ws", "ontology", "o", "read", "load", "document"])).toBe(
      true,
    );
    expect(matches(["ws", "ontology", "o"])).toBe(true);
  });

  it("says so for one refused, missed or taken back too", async () => {
    for (const now of [
      [{ id: "a", applied: { status: "refused", reason: "unresolved" } }],
      [{ id: "a", applied: { status: "missed" } }],
      [],
    ]) {
      const client = new QueryClient();
      client.setQueryData(key, [pending]);
      const invalidate = vi
        .spyOn(client, "invalidateQueries")
        .mockResolvedValue();
      call.mockResolvedValueOnce({ decisions: now });
      await read(client);
      expect(invalidate).toHaveBeenCalledTimes(1);
    }
  });

  it("changes nothing while it still waits, or when none did", async () => {
    for (const before of [[pending], [written], undefined]) {
      const client = new QueryClient();
      if (before) client.setQueryData(key, before);
      const invalidate = vi
        .spyOn(client, "invalidateQueries")
        .mockResolvedValue();
      call.mockResolvedValueOnce({ decisions: before ?? [pending] });
      await read(client);
      expect(invalidate).not.toHaveBeenCalled();
    }
  });
});
