import { QueryClient } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError } from "@/web/api";
import { agentQueries, moreThreads } from "@/web/areas/agent/queries";
import { moreQuestions, questionQueries } from "@/web/areas/ontology/queries";

// Founder's threads and Ask's questions, past the newest 50: Show more reads
// the next page into the list, and each poll after it reads as many again.

vi.mock("@/web/api", async (actual) => ({
  ...(await actual<typeof import("@/web/api")>()),
  api: vi.fn(),
}));
const call = vi.mocked(api);

// What the WFE holds, newest first, in pages of 2.
let held: string[] = [];
const paged = (field: string) => async (path: string) => {
  const from = Number(
    new URL(path, "http://wfe").searchParams.get("pageToken"),
  );
  return {
    [field]: held.slice(from, from + 2).map((id) => ({ id })),
    nextPageToken: from + 2 < held.length ? String(from + 2) : "",
    budget: { usdMicros: String(from) },
  };
};
const read = () => call.mock.calls.map(([path]) => path);
const THREADS = "/v1/workspaces/ws/foundry/agent/threads";
const QUESTIONS = "/v1/workspaces/ws/foundry/ontologies/o/questions";

let qc: QueryClient;
beforeEach(() => {
  qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  held = ["e", "d", "c", "b", "a"];
  call.mockReset();
});

describe("Founder's threads", () => {
  const { queryKey } = agentQueries.threads("ws");
  const ids = () => {
    const d = qc.getQueryData<{ threads: { id: string }[] }>(queryKey);
    return d?.threads.map((t) => t.id);
  };
  const poll = () => qc.fetchQuery(agentQueries.threads("ws"));
  beforeEach(() => void call.mockImplementation(paged("threads") as never));

  it("reads a page more each time, until the last", async () => {
    await poll();
    expect(ids()).toEqual(["e", "d"]);
    await moreThreads(qc, "ws");
    expect(ids()).toEqual(["e", "d", "c", "b"]);
    await moreThreads(qc, "ws");
    expect(ids()).toEqual(held);
    await moreThreads(qc, "ws");
    expect(read()).toEqual([
      THREADS,
      `${THREADS}?pageToken=2`,
      `${THREADS}?pageToken=4`,
    ]);
  });

  it("reads as many again at a poll, a thread that moved up once", async () => {
    await poll();
    await moreThreads(qc, "ws");
    held = ["b", "e", "d", "c", "a"];
    await poll();
    expect(ids()).toEqual(["b", "e", "d", "c"]);
    held = ["b"];
    await poll();
    expect(ids()).toEqual(["b"]);
  });

  it("holds each thread once when the list moves between two pages", async () => {
    await poll();
    held = ["f", ...held];
    await moreThreads(qc, "ws");
    expect(ids()).toEqual(["e", "d", "c"]);
  });

  it("keeps the page a poll under way didn't read", async () => {
    await poll();
    let answer = () => {};
    call.mockImplementationOnce(async (path) => {
      await new Promise<void>((done) => (answer = done));
      return paged("threads")(path) as never;
    });
    const polling = poll().catch(() => {});
    await moreThreads(qc, "ws");
    answer();
    await polling;
    expect(ids()).toEqual(["e", "d", "c", "b"]);
  });

  it("changes nothing when the page can't be read, or Founder is off", async () => {
    await poll();
    call.mockRejectedValueOnce(new ApiError("unavailable", 503));
    await expect(moreThreads(qc, "ws")).rejects.toThrow("unavailable");
    expect(ids()).toEqual(["e", "d"]);
    qc.setQueryData(queryKey, "off");
    call.mockClear();
    await moreThreads(qc, "ws");
    expect(call).not.toHaveBeenCalled();
    expect(qc.getQueryData(queryKey)).toBe("off");
  });
});

describe("Ask's questions", () => {
  beforeEach(() => void call.mockImplementation(paged("questions") as never));

  it.each([
    ["every thread's", "", QUESTIONS, `${QUESTIONS}?pageToken=2`],
    [
      "one thread's",
      "t 1",
      `${QUESTIONS}?threadId=t+1`,
      `${QUESTIONS}?threadId=t+1&pageToken=2`,
    ],
  ])(
    "reads more of %s, the newest page's budget kept",
    async (_, thread, first, next) => {
      const list = questionQueries.list("ws", "o", thread);
      await qc.fetchQuery(list);
      await moreQuestions(qc, "ws", "o", thread);
      expect(read()).toEqual([first, next]);
      await qc.fetchQuery(list);
      expect(read().slice(2)).toEqual([first, next]);
      expect(qc.getQueryData(list.queryKey)).toEqual({
        questions: ["e", "d", "c", "b"].map((id) => ({ id })),
        nextPageToken: "4",
        budget: { usdMicros: "0" },
      });
    },
  );
});
