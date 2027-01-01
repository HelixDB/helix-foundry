import {
  CSRF_HEADER_NAME,
  CSRF_REJECTED_CODE,
  CSRF_RENEWAL_WINDOW_SECONDS,
  type CsrfTokenResponse,
} from "../shared/csrf-contract";
import { LOCAL, SELF_HOSTED } from "../shared/deployment";
import {
  FOUNDRY_AI_ALLOWANCE_USED,
  FOUNDRY_PLAN_ENDED,
  PAUSED_QUERIES,
} from "../shared/wfe";
import { signInPath } from "../shared/return-path";
import { SESSION_EXPIRES_HEADER } from "../shared/session-contract";
import { signedOut, type Refusal } from "./analytics";
import { forgetEdits } from "./areas/agent/gmail-draft-edits";

// Every WFE call goes through the same-origin /papi BFF, which adds the
// session's bearer token: `api("/v1/whoami")` reaches the WFE's /v1/whoami.
// Unsafe methods carry the CSRF token, renewed once if the BFF refuses it.
// A 401 means the session is gone, so the app returns to sign-in. A local
// build (src/shared/deployment.ts) has no session to lose: its token never
// runs out, and a 401 is reported like any other refusal.

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    // The BFF's code ("CSRF_REJECTED"), or the WFE's numeric gRPC code.
    readonly code?: string | number,
    // The WFE's RpcStatus.details, e.g. a google.rpc.ErrorInfo with a reason.
    readonly details?: unknown[],
  ) {
    super(message);
  }
}

/**
 * Whether the WFE refused an action for `reason`, a google.rpc.ErrorInfo's.
 *
 * @example
 * refusedFor(new ApiError("…", 400, 9, [{ reason: "FOUNDRY_PLAN_ENDED" }]), "FOUNDRY_PLAN_ENDED"); // true
 * refusedFor(new TypeError("Failed to fetch"), "FOUNDRY_PLAN_ENDED"); // false
 */
export const refusedFor = (e: unknown, reason: string): boolean =>
  e instanceof ApiError &&
  (e.details || []).some(
    (d) =>
      !!d &&
      typeof d === "object" &&
      (d as { reason?: unknown }).reason === reason,
  );

// Who hears of an action refused because of where the workspace stands, and
// not for what was asked: the shell, which says so once, whichever page asked
// (PlanRefused), or follows it (AllowanceBanner).
const refusalListeners = {
  [FOUNDRY_PLAN_ENDED]: new Set<(message: string, path: string) => void>(),
  [FOUNDRY_AI_ALLOWANCE_USED]: new Set<
    (message: string, path: string) => void
  >(),
};
/**
 * Calls `heard` with the WFE's words and the path asked each time it refuses
 * an action for `reason`, until the function it returns is called.
 */
export function onRefused(
  reason: keyof typeof refusalListeners,
  heard: (message: string, path: string) => void,
) {
  refusalListeners[reason].add(heard);
  return () => void refusalListeners[reason].delete(heard);
}

/**
 * How a call failed, in a word for analytics: too many (429), refused as
 * asked (any other 4xx), or an error (5xx, the network).
 *
 * @example
 * refusalOf(new ApiError("slow down", 429)); // "rate_limit"
 * refusalOf(new ApiError("over budget", 400)); // "refused"
 * refusalOf(new TypeError("Failed to fetch")); // "error"
 */
export const refusalOf = (e: unknown): Refusal =>
  !(e instanceof ApiError) || e.status >= 500
    ? "error"
    : e.status === 429
      ? "rate_limit"
      : "refused";

// When the session's access token is out, or nearly, or not known yet, calls
// take turns under a Web Lock (shared by this origin's tabs) until one reports
// a fresh token, so the BFF spends the single-use refresh token once; see
// SESSION_EXPIRES_HEADER. `sessionExpiresAt` is on this tab's clock. The
// margin keeps a call from reaching the BFF after its token ran out; a token
// that is only nearly out is refreshed safely by parallel calls.
const SESSION_LOCK = "foundry-session",
  SESSION_MARGIN_MS = 10_000;
let sessionExpiresAt = 0;

async function papiFetch(url: string, init: RequestInit): Promise<Response> {
  // A local token and a team session are never refreshed: nothing to spend
  // once.
  if (SELF_HOSTED) return fetch(url, init);
  const fresh = () => Date.now() < sessionExpiresAt - SESSION_MARGIN_MS;
  const run = async () => {
    const res = await fetch(url, init),
      left = Number(res.headers.get(SESSION_EXPIRES_HEADER));
    if (res.status === 401) sessionExpiresAt = 0;
    else if (left > 0)
      // Answers can arrive out of order: an older token's must not win.
      sessionExpiresAt = Math.max(sessionExpiresAt, Date.now() + left * 1000);
    return res;
  };
  if (fresh()) return run();
  const alone = await navigator.locks.request(SESSION_LOCK, () =>
    fresh() ? null : run(),
  );
  return alone ?? run();
}

// This tab's copy of the browser's CSRF token (src/shared/csrf-contract.ts),
// fetched once and shared by concurrent requests.
// `generation` drops a token that arrives after clearCsrfToken().
let csrf: { token: string; renewAt: number } | null = null,
  csrfRequest: Promise<string> | null = null,
  generation = 0;

async function csrfToken(): Promise<string> {
  if (csrf && Date.now() < csrf.renewAt) return csrf.token;
  if (csrfRequest) return csrfRequest;
  const started = generation;
  const request = papiFetch("/papi/csrf", {
    credentials: "same-origin",
    cache: "no-store",
  })
    .then(async (res) => {
      const data = (await res.json().catch(() => null)) as
        | (Partial<CsrfTokenResponse> & { message?: string })
        | null;
      if (!res.ok || typeof data?.token !== "string")
        throw new ApiError(
          data?.message || "Couldn’t secure the request.",
          res.status,
        );
      const seconds = Math.max(
        0,
        (data.expiresInSeconds || 0) - CSRF_RENEWAL_WINDOW_SECONDS,
      );
      if (started === generation)
        csrf = { token: data.token, renewAt: Date.now() + seconds * 1000 };
      return data.token;
    })
    .finally(() => {
      if (csrfRequest === request) csrfRequest = null;
    });
  csrfRequest = request;
  return request;
}

/**
 * Fetches the CSRF token ahead of the tab's first unsafe call, which would
 * wait for it. A failure is left to that call, which asks again.
 */
export function warmCsrfToken() {
  csrfToken().catch(() => {});
}

/** Forgets the CSRF token, e.g. after signing out. */
export function clearCsrfToken() {
  generation++;
  csrf = null;
  csrfRequest = null;
}

async function send(url: string, init: RequestInit, unsafe: boolean) {
  if (!unsafe) return papiFetch(url, init);
  const attempt = async (token: string) =>
    papiFetch(url, {
      ...init,
      headers: { ...(init.headers as object), [CSRF_HEADER_NAME]: token },
    });
  const token = await csrfToken(),
    res = await attempt(token);
  if (res.status !== 403) return res;
  const body = await res
    .clone()
    .json()
    .catch(() => null);
  if (body?.code !== CSRF_REJECTED_CODE) return res;
  if (csrf?.token === token) csrf = null;
  return attempt(await csrfToken());
}

// Set once signing out starts: the page then leaves for sign-in itself, and
// a call refused meanwhile (the session already ended) must not race it there
// with a way back to this page. A page the back button restores from the
// browser's cache is signed out, and its refused calls go to sign-in again.
let signingOut = false;
if (typeof window !== "undefined")
  window.addEventListener?.("pageshow", (e) => {
    if (e.persisted) signingOut = false;
  });

/** Sends the browser to sign-in, coming back to the current page. */
export function goToSignIn() {
  if (signingOut) return;
  clearCsrfToken();
  const { pathname, search, hash } = window.location;
  window.location.assign(signInPath(pathname + search + hash));
}

export async function api<T = any>(
  path: string,
  body?: unknown,
  method?: string,
  extraHeaders?: Record<string, string>,
  // `signIn: false` reports a 401 to the caller instead of leaving the page;
  // `signal` aborts the call.
  options: { signIn?: boolean; signal?: AbortSignal } = {},
): Promise<T> {
  const m = (method || (body === undefined ? "GET" : "POST")).toUpperCase(),
    signIn = options.signIn !== false && !LOCAL;
  const res = await send(
    "/papi" + path,
    {
      method: m,
      credentials: "same-origin",
      cache: "no-store",
      headers: {
        ...(body === undefined ? {} : { "content-type": "application/json" }),
        ...extraHeaders,
      },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: options.signal,
    },
    !["GET", "HEAD"].includes(m),
  ).catch((e) => {
    // The CSRF handshake itself found no session.
    if (e instanceof ApiError && e.status === 401 && signIn) goToSignIn();
    throw e;
  });
  const data =
    res.status === 204
      ? undefined
      : await res.json().catch(() => (res.ok ? undefined : null));
  if (res.status === 401 && signIn) goToSignIn();
  if (!res.ok) {
    const refusal = new ApiError(
      data?.message || data?.error || "Request failed",
      res.status,
      data?.code,
      Array.isArray(data?.details) ? data.details : undefined,
    );
    for (const reason of [
      FOUNDRY_PLAN_ENDED,
      FOUNDRY_AI_ALLOWANCE_USED,
    ] as const)
      if (refusedFor(refusal, reason))
        for (const heard of refusalListeners[reason])
          heard(refusal.message, path);
    throw refusal;
  }
  return data as T;
}

export const number = (n: number | undefined) =>
  new Intl.NumberFormat("en-US").format(n || 0);

// A first word written plainly, taken whole: lowercase letters, apostrophes
// and hyphens, then no letter, digit, underscore, dot, slash, backslash, @,
// apostrophe or hyphen, nor :// or a colon and a digit. A path, a table, a
// key's prefix, an identifier, a host and port, a domain or a URL is no
// plain word.
const PLAIN_FIRST_WORD = /^[a-z][a-z'’-]*(?![\w./@\\'’-]|:\/\/|:\d)/;

/**
 * A WFE message with a capital, for a toast or a label that ends without a
 * period. The WFE's own messages are lowercase fragments. A message whose
 * first word is no plain lowercase word (a file path, a table, a key's
 * prefix, an identifier, a model's name, a host and port, a domain or a URL)
 * keeps that word as written.
 *
 * @example
 * capitalised("the version moved"); // "The version moved"
 * capitalised("the version moved."); // "The version moved."
 * capitalised("contract.md: no text to read"); // unchanged
 * capitalised("localhost:5432 refused the connection"); // unchanged
 * capitalised("https://example.com is not reachable"); // unchanged
 */
export const capitalised = (message: string) =>
  PLAIN_FIRST_WORD.test(message)
    ? message.charAt(0).toUpperCase() + message.slice(1)
    : message;

/** What Foundry says of a database that takes no queries, whatever paused it. */
export const QUERIES_PAUSED =
  "Queries on this database are paused. Contact Helix to turn them back on.";

/**
 * A WFE message as a sentence: capitalised, with a period. Copy the WFE
 * writes as a full sentence (ending in . ! or ?), as for a workspace's own
 * AI provider, stays as written: it may start with a model's name. Its words
 * for paused queries, a refusal's or a job's error, are QUERIES_PAUSED: they
 * name a billing nobody has in Foundry.
 *
 * @example
 * sentence("queries are paused: the workspace has no active plan"); // QUERIES_PAUSED
 * sentence("the load is gone"); // "The load is gone."
 * sentence("events/a.jsonl record 12: not a JSON object"); // "events/a.jsonl record 12: not a JSON object."
 * sentence("claude-opus-5-5 can’t do what this task needs (tool calls or structured answers)."); // unchanged
 */
export const sentence = (message: string) =>
  PAUSED_QUERIES.test(message)
    ? QUERIES_PAUSED
    : /[.!?]$/.test(message)
      ? message
      : capitalised(message) + ".";

// What a browser's fetch throws when the request never reached the site.
const UNREACHED =
  /^(Failed to fetch|Load failed|NetworkError when attempting to fetch resource\.?|fetch failed|Network request failed)$/i;

/**
 * A failure as a sentence for the screen, never the code's own words: a
 * request that never reached Foundry says to check the connection; an
 * answer with nothing to say, or an error of the page's own code (a
 * TypeError and the like), says to try again; any other is the message as a
 * sentence (the WFE's and the site's own say what happened). An action
 * refused because the plan has ended says only why here, its first sentence:
 * the shell says the rest and what to do (onRefused). Nothing, as when a
 * query hasn't failed, is "".
 *
 * @example
 * errorText(new ApiError("permission denied", 403)); // "Permission denied."
 * errorText(new TypeError("Failed to fetch")); // "Couldn’t reach Helix Foundry. Check your connection and try again."
 * errorText(new ApiError("Request failed", 502)); // "Helix Foundry hit a problem. Try again in a moment."
 * errorText(new TypeError("x is undefined")); // "Helix Foundry hit a problem. Try again in a moment."
 * errorText(null); // ""
 */
export function errorText(e: unknown): string {
  if (e == null) return "";
  if (e instanceof TypeError && UNREACHED.test(e.message))
    return "Couldn’t reach Helix Foundry. Check your connection and try again.";
  const message = e instanceof Error ? e.message.trim() : "";
  if (refusedFor(e, FOUNDRY_PLAN_ENDED))
    return sentence(message.split(". ")[0]!);
  return !message ||
    message === "Request failed" ||
    (!(e instanceof ApiError) &&
      /^(TypeError|RangeError|ReferenceError|SyntaxError)$/.test(
        (e as Error).name,
      ))
    ? "Helix Foundry hit a problem. Try again in a moment."
    : sentence(message);
}

/** Ends the session here and at WorkOS, then lands on the sign-in page. */
export async function signOut() {
  signingOut = true;
  let target = "/login";
  try {
    const res = await send(
      "/auth/logout",
      { method: "POST", credentials: "same-origin", cache: "no-store" },
      true,
    );
    const data = await res.json().catch(() => null);
    if (res.ok && typeof data?.logoutUrl === "string") target = data.logoutUrl;
  } catch {
    // Without a session there is nothing to end: go to sign-in anyway.
  }
  clearCsrfToken();
  // What they changed on an email Founder drafted is theirs alone.
  forgetEdits();
  // Its analytics never keep the page from leaving.
  await signedOut().catch(() => undefined);
  window.location.assign(target);
}
