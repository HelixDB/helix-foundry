import { describe, expect, it } from "vitest";

import {
  createRequestLimiter,
  DEFAULT_PACING,
  delay,
  pacingFor,
  SLOW_MS,
  unlimited,
} from "@/web/areas/explore/explorer/lib/request-limiter";

/** A clock the test moves by hand; timers fire when it passes them. */
function fakeClock() {
  let now = 0;
  const timers: { at: number; run: () => void }[] = [];
  return {
    now: () => now,
    setTimeout: (run: () => void, ms: number) =>
      timers.push({ at: now + ms, run }),
    async advance(ms: number) {
      now += ms;
      for (const timer of timers.filter((entry) => entry.at <= now)) {
        timers.splice(timers.indexOf(timer), 1);
        timer.run();
      }
      await Promise.resolve();
      await Promise.resolve();
    },
  };
}

const flush = async () => {
  for (let i = 0; i < 5; i += 1) await Promise.resolve();
};

describe("createRequestLimiter", () => {
  it("lets a burst of 2 through, then paces automatic requests at 1 per second", async () => {
    const clock = fakeClock();
    const limiter = createRequestLimiter(
      { maxInFlight: 5, perSecond: 1, burst: 2 },
      clock,
    );
    const started: number[] = [];
    for (let index = 0; index < 4; index += 1) {
      void limiter.acquire({ automatic: true }).then((release) => {
        started.push(index);
        release?.();
      });
    }
    await flush();
    expect(started).toEqual([0, 1]);
    await clock.advance(999);
    expect(started).toEqual([0, 1]);
    await clock.advance(1);
    await flush();
    expect(started).toEqual([0, 1, 2]);
    await clock.advance(1000);
    await flush();
    expect(started).toEqual([0, 1, 2, 3]);
  });

  it("keeps at most maxInFlight automatic requests in flight", async () => {
    const clock = fakeClock();
    const limiter = createRequestLimiter(
      { maxInFlight: 2, perSecond: 100, burst: 10 },
      clock,
    );
    const releases: (() => void)[] = [];
    for (let index = 0; index < 3; index += 1) {
      void limiter
        .acquire({ automatic: true })
        .then((release) => release && releases.push(release));
    }
    await flush();
    expect(releases).toHaveLength(2);
    releases[0]();
    await flush();
    expect(releases).toHaveLength(3);
  });

  it("sends a user's request at once, but charges it, so the automatic ones after it wait", async () => {
    const clock = fakeClock();
    const limiter = createRequestLimiter(
      { maxInFlight: 2, perSecond: 1, burst: 2 },
      clock,
    );
    const user = await limiter.acquire({ automatic: false });
    expect(user).not.toBeNull();
    await limiter.acquire({ automatic: false });
    let automatic = false;
    void limiter.acquire({ automatic: true }).then(() => {
      automatic = true;
    });
    await flush();
    expect(automatic).toBe(false);
    await clock.advance(1000);
    await flush();
    expect(automatic).toBe(true);
  });

  it("drops a waiting request whose signal aborts", async () => {
    const clock = fakeClock();
    const limiter = createRequestLimiter(
      { maxInFlight: 1, perSecond: 1, burst: 1 },
      clock,
    );
    const first = await limiter.acquire({ automatic: true });
    const controller = new AbortController();
    const waiting = limiter.acquire({
      automatic: true,
      signal: controller.signal,
    });
    controller.abort();
    await expect(waiting).resolves.toBeNull();
    first?.();
    await expect(
      limiter.acquire({ automatic: false, signal: controller.signal }),
    ).resolves.toBeNull();
  });
});

describe("pacingFor", () => {
  it("takes four fifths of the plan's limit, at least the smallest plan's and never more than the limit", () => {
    const limit = (requestsPerSecond: number, burst: number) =>
      pacingFor({ requestsPerSecond, burst });
    expect(limit(5, 10)).toEqual({ maxInFlight: 2, perSecond: 4, burst: 8 });
    expect(limit(1, 2)).toEqual(DEFAULT_PACING);
    expect(limit(1.1, 2)).toEqual(DEFAULT_PACING);
    expect(limit(50, 100)).toEqual({
      maxInFlight: 2,
      perSecond: 40,
      burst: 80,
    });
    // Under the smallest plan's, the limit itself.
    expect(limit(0.5, 1)).toEqual({ maxInFlight: 2, perSecond: 0.5, burst: 1 });
    for (const [rate, burst] of [
      [0.5, 1],
      [1, 2],
      [2, 3],
      [5, 10],
      [7, 9],
    ] as const) {
      expect(limit(rate, burst).perSecond).toBeLessThanOrEqual(rate);
      expect(limit(rate, burst).burst).toBeLessThanOrEqual(burst);
    }
  });

  it("paces as the smallest plan while the limit is unknown, or isn't one", () => {
    expect(pacingFor(undefined)).toEqual(DEFAULT_PACING);
    expect(pacingFor({ requestsPerSecond: 0, burst: 0 })).toEqual(
      DEFAULT_PACING,
    );
    expect(pacingFor({ requestsPerSecond: NaN, burst: 5 })).toEqual(
      DEFAULT_PACING,
    );
    // JSON leaves a zero out.
    expect(
      pacingFor({ requestsPerSecond: 5 } as {
        requestsPerSecond: number;
        burst: number;
      }),
    ).toEqual(DEFAULT_PACING);
  });
});

describe("a limiter whose pace changes", () => {
  /** Queues `count` automatic requests that settle at once; how many have gone. */
  const send = (
    limiter: ReturnType<typeof createRequestLimiter>,
    count: number,
  ) => {
    const sent = { count: 0 };
    for (let i = 0; i < count; i += 1)
      void limiter.acquire({ automatic: true }).then((release) => {
        sent.count += 1;
        release?.();
      });
    return sent;
  };

  it("sends what already waits at the new pace", async () => {
    const clock = fakeClock();
    const limiter = createRequestLimiter(pacingFor(undefined), clock);
    const sent = send(limiter, 12);
    await flush();
    expect(sent.count).toBe(2);
    limiter.pace(pacingFor({ requestsPerSecond: 5, burst: 10 }));
    // 4 a second: one each 250 ms, not the second the first timer was set for.
    await clock.advance(250);
    await flush();
    expect(sent.count).toBe(3);
    await clock.advance(250);
    await flush();
    expect(sent.count).toBe(4);
    limiter.pace(pacingFor({ requestsPerSecond: 1, burst: 2 }));
    await clock.advance(250);
    await flush();
    expect(sent.count).toBe(4);
    await clock.advance(750);
    await flush();
    expect(sent.count).toBe(5);
  });

  it("falls back to the smallest plan's pace for a minute after a refusal", async () => {
    const clock = fakeClock();
    const limiter = createRequestLimiter(
      pacingFor({ requestsPerSecond: 5, burst: 10 }),
      clock,
    );
    limiter.refused();
    const sent = send(limiter, 200);
    await flush();
    expect(sent.count).toBe(0);
    for (let s = 1; s <= 5; s += 1) {
      await clock.advance(1000);
      await flush();
      expect(sent.count).toBe(s);
    }
    await clock.advance(SLOW_MS - 5000);
    await flush();
    const before = sent.count;
    for (let i = 0; i < 4; i += 1) {
      await clock.advance(250);
      await flush();
    }
    expect(sent.count - before).toBe(4);
  });
});

describe("unlimited and delay", () => {
  it("lets everything through and waits as asked", async () => {
    await expect(unlimited().acquire({ automatic: true })).resolves.toBeTypeOf(
      "function",
    );
    await expect(delay(0)).resolves.toBe(true);
    const controller = new AbortController();
    const waiting = delay(10_000, controller.signal);
    controller.abort();
    await expect(waiting).resolves.toBe(false);
  });
});
