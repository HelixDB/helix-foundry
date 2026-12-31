/**
 * Paces the explorer's own requests so they stay inside the gateway's
 * per-database rate limit, which goes by the workspace's plan (pacingFor);
 * the smallest, taken while the plan's isn't known, is 1 request a second
 * with a burst of 2. Over it the gateway answers 429 `rate_limited` at once.
 *
 * Automatic requests (the boot, degree probes, connecting new nodes,
 * background label counts) wait for a slot (at most `maxInFlight` of them at
 * a time) and a token (refilled at `perSecond`, up to `burst`). Requests the
 * user asked for (query dock runs included) go right away, but still take a
 * token, so the automatic ones that follow them wait their turn instead of
 * tripping the limit.
 */

export interface RequestPacing {
  /** Automatic requests in flight at once. */
  maxInFlight: number;
  /** Tokens added per second. */
  perSecond: number;
  /** Most tokens kept (and the lowest the balance goes is -burst). */
  burst: number;
}

export const DEFAULT_PACING: Readonly<RequestPacing> = Object.freeze({
  maxInFlight: 2,
  perSecond: 1,
  burst: 2,
});

/** The part of a database's limit this page takes, leaving the rest to its other readers. */
const SHARE = 0.8;

/**
 * How to pace a database's requests under its plan's limit. The limit is
 * the database's, shared with everyone who reads it (another tab, a
 * teammate, an agent), so a page takes four fifths of the rate and of the
 * burst, but never less than the smallest plan's 1 a second and 2 at once
 * where the limit allows them, nor more than the limit. A limit that is
 * unknown, or not one, paces as the smallest plan. However fast the plan,
 * two automatic requests are in flight at most: each may read thousands of
 * rows, and more at once slows them all.
 *
 * @example
 * pacingFor({ requestsPerSecond: 5, burst: 10 }); // { maxInFlight: 2, perSecond: 4, burst: 8 }
 * pacingFor({ requestsPerSecond: 1, burst: 2 }); // { maxInFlight: 2, perSecond: 1, burst: 2 }
 * pacingFor(undefined); // { maxInFlight: 2, perSecond: 1, burst: 2 }
 */
export function pacingFor(
  limit: { requestsPerSecond: number; burst: number } | undefined,
): RequestPacing {
  if (!limit || !(limit.requestsPerSecond > 0) || !(limit.burst >= 1))
    return DEFAULT_PACING;
  const share = (value: number, least: number) =>
    Math.min(value, Math.max(least, value * SHARE));
  return {
    maxInFlight: DEFAULT_PACING.maxInFlight,
    perSecond: share(limit.requestsPerSecond, DEFAULT_PACING.perSecond),
    burst: Math.floor(share(limit.burst, DEFAULT_PACING.burst)),
  };
}

/** How long a refused limiter keeps to the smallest plan's pace. */
export const SLOW_MS = 60_000;

/** Waits before retrying an explorer read the database rate-limited (inner 429 `rate_limited`). */
export const RATE_LIMIT_RETRY_DELAYS_MS: readonly number[] = Object.freeze([
  1000, 2000, 4000,
]);

export interface RequestLimiter {
  /**
   * Resolves with a release function once the request may go, or null when
   * `signal` aborted first. Call release when the request settles.
   */
  acquire(opts: {
    automatic: boolean;
    signal?: AbortSignal;
  }): Promise<(() => void) | null>;
  /** The database's pace changed (its plan did): applies from now on. */
  pace(pacing: RequestPacing): void;
  /**
   * The database refused a request over its limit: others are reading it
   * too, or the limit isn't what it was. No token is left, and for
   * `SLOW_MS` the pace is the smallest plan's.
   */
  refused(): void;
}

interface Waiter {
  resolve: (release: (() => void) | null) => void;
  signal?: AbortSignal;
  onAbort?: () => void;
}

export function createRequestLimiter(
  pacing: Partial<RequestPacing> = {},
  clock: {
    now: () => number;
    setTimeout: (run: () => void, ms: number) => unknown;
  } = {
    now: () => Date.now(),
    setTimeout: (run, ms) => setTimeout(run, ms),
  },
): RequestLimiter {
  let full: RequestPacing = { ...DEFAULT_PACING, ...pacing };
  let slowUntil = -Infinity;
  /** The pace now: the full one, or no faster than the smallest plan's after a refusal. */
  const now = (): RequestPacing =>
    clock.now() >= slowUntil
      ? full
      : {
          maxInFlight: full.maxInFlight,
          perSecond: Math.min(full.perSecond, DEFAULT_PACING.perSecond),
          burst: Math.min(full.burst, DEFAULT_PACING.burst),
        };
  let tokens = full.burst;
  let refilledAt = clock.now();
  let inFlight = 0;
  let timerPending = false;
  const queue: Waiter[] = [];

  const refill = () => {
    const at = clock.now();
    const { burst, perSecond } = now();
    tokens = Math.min(burst, tokens + ((at - refilledAt) / 1000) * perSecond);
    refilledAt = at;
  };

  const release = () => {
    let done = false;
    return () => {
      if (done) return;
      done = true;
      inFlight = Math.max(0, inFlight - 1);
      pump();
    };
  };

  const pump = () => {
    refill();
    const { maxInFlight, perSecond } = now();
    while (queue.length > 0 && inFlight < maxInFlight && tokens >= 1) {
      const waiter = queue.shift()!;
      if (waiter.onAbort)
        waiter.signal?.removeEventListener("abort", waiter.onAbort);
      tokens -= 1;
      inFlight += 1;
      waiter.resolve(release());
    }
    if (
      queue.length > 0 &&
      inFlight < maxInFlight &&
      tokens < 1 &&
      !timerPending
    ) {
      // Wake up when the next token is in.
      timerPending = true;
      const wait = Math.max(1, Math.ceil(((1 - tokens) / perSecond) * 1000));
      clock.setTimeout(() => {
        timerPending = false;
        pump();
      }, wait);
    }
  };

  return {
    acquire({ automatic, signal }) {
      if (signal?.aborted) return Promise.resolve(null);
      if (!automatic) {
        refill();
        tokens = Math.max(-now().burst, tokens - 1);
        return Promise.resolve(() => {});
      }
      return new Promise((resolve) => {
        const waiter: Waiter = { resolve, signal };
        if (signal) {
          waiter.onAbort = () => {
            const index = queue.indexOf(waiter);
            if (index >= 0) queue.splice(index, 1);
            resolve(null);
          };
          signal.addEventListener("abort", waiter.onAbort, { once: true });
        }
        queue.push(waiter);
        pump();
      });
    },
    pace(next) {
      refill();
      full = next;
      // What waits was timed at the old pace: time it again.
      timerPending = false;
      pump();
    },
    refused() {
      refill();
      tokens = Math.min(tokens, 0);
      slowUntil = clock.now() + SLOW_MS;
    },
  };
}

/** A limiter that lets everything through (an injected transport without the gateway's limits). */
export function unlimited(): RequestLimiter {
  return {
    acquire: ({ signal }) => Promise.resolve(signal?.aborted ? null : () => {}),
    pace: () => {},
    refused: () => {},
  };
}

/** Resolves after `ms`, or early with false when `signal` aborts. */
export function delay(ms: number, signal?: AbortSignal): Promise<boolean> {
  if (signal?.aborted) return Promise.resolve(false);
  if (ms <= 0) return Promise.resolve(true);
  return new Promise((resolve) => {
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve(true);
    }, ms);
    const onAbort = () => {
      clearTimeout(timer);
      resolve(false);
    };
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}
