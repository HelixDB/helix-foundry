import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { parseUsageBatch, type UsageBatch } from "@/shared/usage";

// The hosted site's product analytics (src/web/analytics.ts): nothing is
// sent or kept without a client id; a sign-in is reported when the tab that
// started it is signed in; a job is reported when it starts and, once, when
// a read sees it end. src/web/telemetry.tsx keeps page titles out and
// turns on everything the tracker records, replays with the paths masked.

const sdk = vi.hoisted(() => ({
  track: vi.fn(),
  isTrackerAvailable: vi.fn(() => true),
  getTracker: vi.fn(() => ({
    getTrackingIds: (): { anonId: string | null; sessionId: string | null } =>
      sdk.ids,
  })),
  ids: { anonId: "anon_1", sessionId: "sess_1" } as {
    anonId: string | null;
    sessionId: string | null;
  },
  profile: null as string | null,
  getProfileId: vi.fn((): string | null => sdk.profile),
  identify: vi.fn(),
  clearProfile: vi.fn(),
  trackError: vi.fn(),
  setGlobalProperties: vi.fn(),
}));
vi.mock("@databuddy/sdk", () => sdk);

/** A Storage that holds values in a Map, or throws like a blocked one. */
function fakeStorage(blocked = false) {
  const values = new Map<string, string>();
  const guard = () => {
    if (blocked) throw new DOMException("blocked", "SecurityError");
  };
  return {
    values,
    getItem: (k: string) => (guard(), values.get(k) ?? null),
    setItem: (k: string, v: string) => (guard(), void values.set(k, v)),
    removeItem: (k: string) => (guard(), void values.delete(k)),
  };
}

/** A browser of its own, and X's built-in browser on Android. */
const CHROME =
  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36";
const X_ANDROID =
  "Mozilla/5.0 (Linux; Android 14; Pixel 7 Build/TQ3A.230805.001; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/120.0.6099.144 Mobile Safari/537.36 TwitterAndroid";

let local: ReturnType<typeof fakeStorage>,
  session: ReturnType<typeof fakeStorage>;

/** analytics.ts as a build with `clientId` (empty: none) loads it. */
const load = async (clientId = "client-test", blocked = false) => {
  vi.stubEnv("NEXT_PUBLIC_DATABUDDY_CLIENT_ID", clientId);
  local = fakeStorage(blocked);
  session = fakeStorage(blocked);
  vi.stubGlobal("localStorage", local);
  vi.stubGlobal("sessionStorage", session);
  vi.stubGlobal("location", {
    origin: "https://foundry.helix-db.com",
    pathname: "/login",
  });
  vi.stubGlobal("navigator", { userAgent: CHROME });
  vi.resetModules();
  return import("@/web/analytics");
};

const sent = () => sdk.track.mock.calls;
const PENDING = "foundry.analytics.pending.v1";
const NOW = Date.parse("2026-12-01T09:00:00Z"),
  DAY_MS = 24 * 60 * 60 * 1000;

beforeEach(() => {
  sdk.track.mockReset();
  sdk.getTracker.mockClear();
  sdk.isTrackerAvailable.mockReset().mockReturnValue(true);
  sdk.ids = { anonId: "anon_1", sessionId: "sess_1" };
  sdk.setGlobalProperties.mockReset();
  sdk.identify.mockClear();
  sdk.clearProfile.mockClear();
  sdk.trackError.mockClear();
});
afterEach(() => {
  vi.unstubAllEnvs();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("trackEvent", () => {
  it("sends an event and its properties", async () => {
    const a = await load();
    a.trackEvent("connector_created", { kind: "postgres" });
    a.trackEvent("onboarding_shown");
    expect(sent()).toEqual([
      ["connector_created", { kind: "postgres" }],
      ["onboarding_shown", undefined],
    ]);
  });

  it("sends nothing without a client id", async () => {
    const a = await load("");
    expect(a.DATABUDDY_CLIENT_ID).toBe("");
    a.trackEvent("sample_clicked");
    await a.signInStarted("github");
    await a.trackBeforeLeaving("upgrade_clicked", {
      tier: "pro",
      from: "free",
    });
    a.jobStarted({ job: "load" }, "load_1");
    expect(sent()).toEqual([]);
    expect(sdk.isTrackerAvailable).not.toHaveBeenCalled();
    expect(local.values.size + session.values.size).toBe(0);
  });
});

describe("sign-in", () => {
  it("reports the sign-in this tab started, once", async () => {
    const a = await load();
    await a.signInStarted("google");
    a.signedIn("onboarding");
    a.signedIn("onboarding");
    expect(sent()).toEqual([
      ["sign_in_started", { method: "google", in_app: "none" }],
      ["login_completed", { destination: "onboarding", in_app: "none" }],
    ]);
    expect(session.values.size).toBe(0);
  });

  it("says which app's built-in browser the sign-in ran in", async () => {
    const a = await load();
    vi.stubGlobal("navigator", { userAgent: X_ANDROID });
    await a.signInStarted("password");
    a.signedIn("workspace");
    expect(sent()).toEqual([
      ["sign_in_started", { method: "password", in_app: "x" }],
      ["login_completed", { destination: "workspace", in_app: "x" }],
    ]);
  });

  it("reports nothing for a session the tab didn't start", async () => {
    const a = await load();
    a.signedIn("workspace");
    expect(sent()).toEqual([]);
  });

  it("carries the first touch on the sign-up funnel's events", async () => {
    const a = await load();
    const ft = await import("@/web/first-touch");
    ft.noteFirstTouch({
      search: "?utm_source=www&utm_medium=hero&utm_campaign=foundry",
      pathname: "/login",
      host: "foundry.helix-db.com",
      referrer: "https://www.helix-db.com/",
    });
    const touch = {
      first_source: "www",
      first_medium: "hero",
      first_campaign: "foundry",
      first_referrer: "www.helix-db.com",
      first_landing: "/login",
    };
    await a.signInStarted("github");
    a.signedIn("onboarding");
    a.trackEvent("workspace_created", a.firstTouch());
    expect(sent()).toEqual([
      ["sign_in_started", { method: "github", in_app: "none", ...touch }],
      [
        "login_completed",
        { destination: "onboarding", in_app: "none", ...touch },
      ],
      ["workspace_created", touch],
    ]);
  });

  it("still reports the start when storage is blocked", async () => {
    const a = await load("client-test", true);
    await a.signInStarted("microsoft");
    a.signedIn("workspace");
    expect(sent()).toEqual([
      ["sign_in_started", { method: "microsoft", in_app: "none" }],
    ]);
  });
});

describe("the signed-in user", () => {
  it("is identified by the backend's id with their email and name, and forgotten after signing out", async () => {
    const a = await load();
    vi.stubGlobal("navigator", { sendBeacon: () => true });
    a.identifyUser("user_1", { email: "ada@example.com", name: "Ada" });
    // Details it lacks stay off the profile.
    a.identifyUser("user_1", { email: "", name: undefined });
    a.identifyUser("user_1");
    a.identifyUser("", { email: "ada@example.com" });
    expect(sdk.identify.mock.calls).toEqual([
      ["user_1", { email: "ada@example.com", name: "Ada" }],
      ["user_1", {}],
      ["user_1", {}],
    ]);
    // Events carry the email too, for the team's dashboard.
    expect(sdk.setGlobalProperties.mock.calls).toEqual([
      [{ user_email: "ada@example.com", workspace_owner: undefined }],
    ]);
    await a.signedOut();
    expect(sdk.clearProfile).toHaveBeenCalledOnce();
    expect(sdk.setGlobalProperties).toHaveBeenLastCalledWith({
      workspace_id: undefined,
      workspace_slug: undefined,
      workspace_name: undefined,
      workspace_role: undefined,
      workspace_owner: undefined,
      user_email: undefined,
    });
  });

  it("tags every event with the workspace open, its owner while it's them, and drops both at sign-out", async () => {
    const a = await load();
    vi.stubGlobal("navigator", { sendBeacon: () => true });
    const acme = {
      id: "ws_1",
      slug: "acme",
      name: "Acme",
      role: "owner",
    } as const;
    const globex = {
      id: "ws_2",
      slug: "globex",
      name: "Globex",
      role: "member",
    } as const;
    // The workspace may open before the user is identified (child effects
    // run first): the owner follows whichever comes last.
    a.workspaceOpened(acme);
    a.identifyUser("user_1", { email: "ada@example.com" });
    a.workspaceOpened(globex);
    expect(sdk.setGlobalProperties.mock.calls).toEqual([
      [
        {
          workspace_id: "ws_1",
          workspace_slug: "acme",
          workspace_name: "Acme",
          workspace_role: "owner",
          workspace_owner: undefined,
        },
      ],
      [
        {
          user_email: "ada@example.com",
          workspace_owner: "acme ada@example.com",
        },
      ],
      [
        {
          workspace_id: "ws_2",
          workspace_slug: "globex",
          workspace_name: "Globex",
          workspace_role: "member",
          workspace_owner: undefined,
        },
      ],
    ]);
    await a.signedOut();
    expect(sdk.setGlobalProperties).toHaveBeenLastCalledWith({
      workspace_id: undefined,
      workspace_slug: undefined,
      workspace_name: undefined,
      workspace_role: undefined,
      workspace_owner: undefined,
      user_email: undefined,
    });
  });

  it("is neither identified nor forgotten without a client id", async () => {
    const a = await load("");
    a.identifyUser("user_1");
    a.workspaceOpened({
      id: "ws_1",
      slug: "acme",
      name: "Acme",
      role: "owner",
    });
    await a.signedOut();
    expect(sdk.identify).not.toHaveBeenCalled();
    expect(sdk.clearProfile).not.toHaveBeenCalled();
    expect(sdk.setGlobalProperties).not.toHaveBeenCalled();
  });
});

describe("pageCrashed", () => {
  it("reports the crash and its error, or nothing without a client id", async () => {
    const error = new TypeError("x is undefined");
    (await load("")).pageCrashed(error, false);
    expect(sent()).toEqual([]);
    const a = await load();
    a.pageCrashed(error, false);
    a.pageCrashed(new Error("ChunkLoadError"), true);
    expect(sent()).toEqual([
      ["page_crashed", { cause: "error" }],
      ["page_crashed", { cause: "stale_build" }],
    ]);
    expect(sdk.trackError).toHaveBeenCalledWith("x is undefined", {
      error_type: "TypeError",
      stack: error.stack,
    });
  });
});

describe("trackBeforeLeaving", () => {
  /** navigator.sendBeacon, answering `queued`; what it was given. */
  const beacon = (queued = true) => {
    const beacons: { url: string; body: Blob }[] = [];
    vi.stubGlobal("navigator", {
      userAgent: CHROME,
      sendBeacon: (url: string, body: Blob) => (
        beacons.push({ url, body }),
        queued
      ),
    });
    return beacons;
  };

  it("beacons the event to the events API, as the tracker's visitor", async () => {
    const a = await load();
    const beacons = beacon();
    await a.signInStarted("github");
    expect(sent()).toEqual([]);
    expect(beacons).toHaveLength(1);
    expect(beacons[0].url).toBe(
      "https://basket.databuddy.cc/track?website_id=client-test",
    );
    expect(beacons[0].body.type).toBe("text/plain;charset=utf-8");
    expect(JSON.parse(await beacons[0].body.text())).toEqual({
      eventId: expect.any(String),
      name: "sign_in_started",
      properties: { method: "github", in_app: "none" },
      anonymousId: "anon_1",
      sessionId: "sess_1",
      anonymizeVisitorIds: true,
      path: "https://foundry.helix-db.com/login",
      source: "browser",
      websiteId: "client-test",
    });
  });

  it("beacons as the signed-in user, in the workspace open", async () => {
    const a = await load();
    const beacons = beacon();
    sdk.profile = "user_1";
    a.identifyUser("user_1", { email: "ada@example.com" });
    a.workspaceOpened({
      id: "ws_1",
      slug: "acme",
      name: "Acme",
      role: "owner",
    });
    await a.trackBeforeLeaving("upgrade_clicked", {
      tier: "pro",
      from: "free",
    });
    sdk.profile = null;
    expect(JSON.parse(await beacons[0].body.text())).toMatchObject({
      name: "upgrade_clicked",
      properties: {
        user_email: "ada@example.com",
        workspace_id: "ws_1",
        workspace_slug: "acme",
        workspace_name: "Acme",
        workspace_role: "owner",
        workspace_owner: "acme ada@example.com",
        tier: "pro",
        from: "free",
      },
      profileId: "user_1",
    });
  });

  it("names a fixed path in place of a page's that names ids", async () => {
    const a = await load();
    vi.stubGlobal("location", {
      origin: "https://foundry.helix-db.com",
      pathname: "/data/connections/conn_1",
    });
    const beacons = beacon();
    await a.trackBeforeLeavingAt("/data", "connector_sign_in_started", {
      kind: "github",
    });
    expect(JSON.parse(await beacons[0].body.text())).toMatchObject({
      name: "connector_sign_in_started",
      properties: { kind: "github" },
      path: "https://foundry.helix-db.com/data",
    });
  });

  it("goes through the tracker when the beacon is refused", async () => {
    const a = await load();
    beacon(false);
    await a.trackBeforeLeaving("sign_in_started", {
      method: "github",
      in_app: "none",
    });
    expect(sent()).toEqual([
      ["sign_in_started", { method: "github", in_app: "none" }],
    ]);
  });

  // The tracker, which drops it, has no visitor while the visitor opts out.
  it("goes through the tracker when it has no visitor", async () => {
    const a = await load();
    const beacons = beacon();
    sdk.ids = { anonId: null, sessionId: null };
    await a.trackBeforeLeaving("sign_in_started", {
      method: "google",
      in_app: "none",
    });
    expect(beacons).toEqual([]);
    expect(sent()).toEqual([
      ["sign_in_started", { method: "google", in_app: "none" }],
    ]);
  });

  // Never a visitor id the SDK reads from storage, which it would before the
  // tracker loads, or when it is blocked.
  it("goes through the tracker when it never loads", async () => {
    vi.useFakeTimers();
    const a = await load();
    const beacons = beacon();
    sdk.isTrackerAvailable.mockReturnValue(false);
    sdk.getTracker.mockReturnValueOnce(null as never);
    const done = a.trackBeforeLeaving("upgrade_clicked", {
      tier: "pro",
      from: "free",
    });
    await vi.advanceTimersByTimeAsync(1100);
    await done;
    expect(beacons).toEqual([]);
    expect(sent()).toEqual([
      ["upgrade_clicked", { tier: "pro", from: "free" }],
    ]);
  });

  it("waits for the tracker to load before sending", async () => {
    vi.useFakeTimers();
    const a = await load();
    sdk.isTrackerAvailable.mockReturnValue(false);
    let left = false;
    void a.signInStarted("github").then(() => (left = true));
    await vi.advanceTimersByTimeAsync(200);
    expect(left).toBe(false);
    expect(sent()).toEqual([]);
    sdk.isTrackerAvailable.mockReturnValue(true);
    await vi.advanceTimersByTimeAsync(50);
    expect(left).toBe(true);
    expect(sent()).toEqual([
      ["sign_in_started", { method: "github", in_app: "none" }],
    ]);
  });

  it("lets the page leave after a second without the tracker", async () => {
    vi.useFakeTimers();
    const a = await load();
    sdk.isTrackerAvailable.mockReturnValue(false);
    let left = false;
    void a
      .trackBeforeLeaving("upgrade_clicked", { tier: "max", from: "pro" })
      .then(() => (left = true));
    await vi.advanceTimersByTimeAsync(950);
    expect(left).toBe(false);
    await vi.advanceTimersByTimeAsync(100);
    expect(left).toBe(true);
    // Queued in the SDK, in case the tracker loads before the page goes.
    expect(sent()).toEqual([["upgrade_clicked", { tier: "max", from: "pro" }]]);
  });
});

describe("jobs", () => {
  it("reports a generation's start once and its end with its source", async () => {
    const a = await load();
    a.jobStarted({ job: "generation", source: "sample" }, "gen_1");
    a.jobStarted({ job: "generation", source: "sample" }, "gen_1");
    a.jobStarted({ job: "generation", source: "ai" }, "gen_2");
    a.jobSeen("generation", [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_RUNNING" },
      { id: "gen_2", status: "ONTOLOGY_GENERATION_STATUS_FAILED" },
    ]);
    a.jobSeen("generation", [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
      { id: "gen_2", status: "ONTOLOGY_GENERATION_STATUS_FAILED" },
    ]);
    expect(sent()).toEqual([
      ["generation_started", { source: "sample" }],
      ["generation_started", { source: "ai" }],
      ["generation_failed", { source: "ai" }],
      ["generation_succeeded", { source: "sample" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reports the kind of scope a question was sent, and none for one that inherits its thread's", async () => {
    const a = await load();
    a.jobStarted({ job: "question", scope: "pick" }, "q_s1");
    a.jobStarted({ job: "question", scope: "all" }, "q_s2");
    a.jobStarted({ job: "question" }, "q_s3");
    expect(sent()).toEqual([
      ["question_asked", { via: "site", scope: "pick" }],
      ["question_asked", { via: "site", scope: "all" }],
      ["question_asked", { via: "site" }],
    ]);
  });

  it("reports a subgraph reload's start by number and mode, and its end", async () => {
    const a = await load();
    a.jobStarted({ job: "reload", mode: "same", subgraphs: 1 }, "job_r1");
    a.jobStarted({ job: "reload", mode: "remap", subgraphs: 3 }, "job_r2");
    a.jobStarted({ job: "reload", mode: "same", subgraphs: 2 }, "job_r3");
    a.jobStarted({ job: "reload", mode: "same", subgraphs: 2 }, "job_r4");
    // A job without an id (the WFE answered none live) starts nothing.
    a.jobStarted({ job: "reload", mode: "same", subgraphs: 1 }, undefined);
    a.jobSeen("reload", [
      { id: "job_r1", status: "running" },
      { id: "job_r2", status: "failed" },
      // Another kind of job, or one this browser didn't start, says nothing.
      { id: "job_other", status: "succeeded" },
    ]);
    a.jobSeen("reload", [
      { id: "job_r1", status: "succeeded" },
      { id: "job_r3", status: "budget_exhausted" },
      { id: "job_r4", status: "cancelled" },
    ]);
    expect(sent()).toEqual([
      ["subgraph_reload_started", { subgraphs: 1, mode: "same" }],
      ["subgraph_reload_started", { subgraphs: 3, mode: "remap" }],
      ["subgraph_reload_started", { subgraphs: 2, mode: "same" }],
      ["subgraph_reload_started", { subgraphs: 2, mode: "same" }],
      ["subgraph_reload_ended", { status: "failed" }],
      ["subgraph_reload_ended", { status: "succeeded" }],
      ["subgraph_reload_ended", { status: "budget_exhausted" }],
      ["subgraph_reload_ended", { status: "cancelled" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reports a Founder turn's end with where its thread ran", async () => {
    const a = await load();
    a.jobStarted(
      { job: "agent_turn", section: "ask", runtime: "claude_code" },
      "turn_1",
    );
    a.jobStarted(
      { job: "agent_turn", section: "data", runtime: "api" },
      "turn_2",
    );
    // A runtime it doesn't know, read back from storage, is the worker's.
    a.jobStarted(
      { job: "agent_turn", section: "none", runtime: "gemini" as "api" },
      "turn_3",
    );
    a.jobSeen("agent_turn", [
      { id: "turn_1", status: "done", steps: 3 },
      { id: "turn_2", status: "failed", steps: 1 },
      { id: "turn_3", status: "cancelled" },
    ]);
    expect(sent()).toEqual([
      ["agent_turn_started", { section: "ask" }],
      ["agent_turn_started", { section: "data" }],
      ["agent_turn_started", { section: "none" }],
      [
        "agent_turn_ended",
        { runtime: "claude_code", section: "ask", status: "done", steps: 3 },
      ],
      [
        "agent_turn_ended",
        { runtime: "api", section: "data", status: "failed", steps: 1 },
      ],
      [
        "agent_turn_ended",
        { runtime: "api", section: "none", status: "cancelled", steps: 0 },
      ],
    ]);
  });

  it("starts a queued message's turn once Founder takes it, and forgets one removed from the queue", async () => {
    const a = await load();
    const held = {
      job: "agent_turn",
      section: "ask",
      runtime: "api",
      held: true,
    } as const;
    a.jobStarted(held, "turn_h1", false);
    a.jobStarted(held, "turn_h2", false);
    a.jobStarted(held, "turn_h3", false);
    a.jobSeen("agent_turn", [
      { id: "turn_h1", status: "held" },
      { id: "turn_h2", status: "held" },
      { id: "turn_h3", status: "held" },
    ]);
    expect(sent()).toEqual([]);
    a.jobSeen("agent_turn", [
      { id: "turn_h1", status: "running" },
      // Removed before it started: neither a start nor an end.
      { id: "turn_h2", status: "cancelled", startedAt: null },
      // Taken and ended between two reads.
      {
        id: "turn_h3",
        status: "done",
        steps: 1,
        startedAt: "2026-12-07T10:00:00Z",
      },
    ]);
    a.jobSeen("agent_turn", [
      { id: "turn_h1", status: "cancelled", startedAt: "2026-12-07T10:00:00Z" },
    ]);
    expect(sent()).toEqual([
      ["agent_turn_started", { section: "ask" }],
      ["agent_turn_started", { section: "ask" }],
      [
        "agent_turn_ended",
        { runtime: "api", section: "ask", status: "done", steps: 1 },
      ],
      [
        "agent_turn_ended",
        { runtime: "api", section: "ask", status: "cancelled", steps: 0 },
      ],
    ]);
    // The removed one is forgotten; the others are kept as ended turns.
    expect(Object.keys(JSON.parse(local.values.get(PENDING)!)).sort()).toEqual([
      "turn_h1",
      "turn_h3",
    ]);
  });

  it("follows the questions Founder asks in a turn this browser started, and no other", async () => {
    vi.useFakeTimers({ now: NOW });
    const a = await load();
    a.jobStarted(
      { job: "agent_turn", section: "ask", runtime: "api" },
      "turn_1",
    );
    a.founderAsked("turn_1", "q_f1");
    a.founderAsked("turn_1", "q_f2");
    // The same question again (its get_question, a re-read) is one question.
    a.founderAsked("turn_1", "q_f1");
    // A turn this browser didn't start: an old thread's asks ended long ago.
    a.founderAsked("turn_other", "q_old");
    a.jobSeen("question", [
      { id: "q_f1", status: "answered" },
      { id: "q_f2", status: "cannot_answer" },
      { id: "q_old", status: "answered" },
    ]);
    // Ended, its question is still the turn's: a reload mid-turn reads the
    // turn's events from the start again, and counts it no second time.
    a.founderAsked("turn_1", "q_f1");
    a.jobSeen("question", [{ id: "q_f1", status: "answered" }]);
    a.jobSeen("agent_turn", [{ id: "turn_1", status: "done", steps: 2 }]);
    expect(JSON.parse(local.values.get(PENDING)!)).toEqual({
      turn_1: { job: "ended_turn", asked: ["q_f1", "q_f2"], at: NOW },
    });
    // Seen to end before its events were read (the tab left mid-turn): an
    // ask they hold is still this browser's, once, for a day.
    a.founderAsked("turn_1", "q_f3");
    a.founderAsked("turn_1", "q_f2");
    a.jobSeen("question", [
      { id: "q_f3", status: "answered" },
      { id: "q_f2", status: "answered" },
    ]);
    a.jobSeen("agent_turn", [{ id: "turn_1", status: "done", steps: 2 }]);
    // Something else under the turn's id isn't a turn.
    a.jobStarted({ job: "load" }, "load_x");
    a.founderAsked("load_x", "q_f4");
    expect(sent()).toEqual([
      ["agent_turn_started", { section: "ask" }],
      ["question_asked", { via: "founder" }],
      ["question_asked", { via: "founder" }],
      ["question_ended", { status: "answered", via: "founder" }],
      ["question_answered", { via: "founder" }],
      ["question_ended", { status: "cannot_answer", via: "founder" }],
      ["question_unanswered", { status: "cannot_answer", via: "founder" }],
      [
        "agent_turn_ended",
        { runtime: "api", section: "ask", status: "done", steps: 2 },
      ],
      ["question_asked", { via: "founder" }],
      ["question_ended", { status: "answered", via: "founder" }],
      ["question_answered", { via: "founder" }],
      ["load_started", { staged: false }],
    ]);
  });

  it("follows the questions of the turn a card run goes on in, without counting it a message's turn", async () => {
    vi.useFakeTimers({ now: NOW });
    const a = await load();
    a.jobStarted({ job: "agent_turn", continued: true }, "turn_c", false);
    a.founderAsked("turn_c", "q_c1");
    a.founderAsked("turn_c", "q_c1");
    a.jobSeen("agent_turn", [{ id: "turn_c", status: "done", steps: 4 }]);
    // Read after it ended, its ask is still this browser's, once.
    a.founderAsked("turn_c", "q_c1");
    a.jobSeen("question", [{ id: "q_c1", status: "answered" }]);
    expect(sent()).toEqual([
      ["question_asked", { via: "founder" }],
      ["question_ended", { status: "answered", via: "founder" }],
      ["question_answered", { via: "founder" }],
    ]);
    expect(JSON.parse(local.values.get(PENDING)!)).toEqual({
      turn_c: { job: "ended_turn", asked: ["q_c1"], at: NOW },
    });
  });

  it("forgets an ended turn after a day, and reads its asks from storage without trusting them", async () => {
    vi.useFakeTimers({ now: NOW });
    const a = await load();
    local.values.set(
      PENDING,
      JSON.stringify({
        old: { job: "ended_turn", asked: [], at: NOW - DAY_MS },
        bad: { job: "ended_turn", asked: "q_1", at: NOW },
        live: {
          job: "agent_turn",
          section: "ask",
          runtime: "api",
          asked: { q_2: true },
          at: NOW,
        },
      }),
    );
    a.founderAsked("old", "q_0");
    a.founderAsked("bad", "q_1");
    a.founderAsked("live", "q_2");
    const kept = JSON.parse(local.values.get(PENDING)!);
    expect(Object.keys(kept).sort()).toEqual(["bad", "live", "q_1", "q_2"]);
    expect(kept.bad.asked).toEqual(["q_1"]);
    expect(kept.live.asked).toEqual(["q_2"]);
    // The old turn was dropped: none of its asks is this browser's.
    expect(sent()).toEqual([
      ["question_asked", { via: "founder" }],
      ["question_asked", { via: "founder" }],
    ]);
  });

  it("reads a question's `via` from storage without trusting it", async () => {
    const a = await load();
    local.values.set(
      PENDING,
      JSON.stringify({
        q1: { job: "question", via: "<b>", at: Date.now() },
        q2: { job: "question", via: "founder", at: Date.now() },
      }),
    );
    a.jobSeen("question", [
      { id: "q1", status: "failed" },
      { id: "q2", status: "failed" },
    ]);
    expect(sent()).toEqual([
      ["question_unanswered", { status: "failed", via: "site" }],
      ["question_unanswered", { status: "failed", via: "founder" }],
    ]);
  });

  it("takes up the load a first draft started here queued, by its version and time, once a read of loads names it", async () => {
    const a = await load();
    const done = "2026-12-01T09:00:00.000Z",
      soon = "2026-12-01T09:00:01.000Z",
      later = "2026-12-01T10:00:00.000Z";
    a.jobStarted({ job: "generation", source: "ai" }, "gen_1");
    // A draft that loads nothing, one without its time, and one this
    // browser didn't start.
    a.jobStarted({ job: "generation", source: "ai" }, "gen_2");
    a.jobStarted({ job: "generation", source: "ai" }, "gen_4");
    a.jobSeen("generation", [
      {
        id: "gen_1",
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        loadWhenReady: true,
        resultVersionId: "v1",
        finishedAt: done,
      },
      {
        id: "gen_2",
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        resultVersionId: "v2",
        finishedAt: done,
      },
      {
        id: "gen_4",
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        loadWhenReady: true,
        resultVersionId: "v4",
        finishedAt: null,
      },
      {
        id: "gen_3",
        status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
        loadWhenReady: true,
        resultVersionId: "v3",
        finishedAt: done,
      },
    ]);
    expect(JSON.parse(local.values.get(PENDING)!)).toEqual({
      "first-draft:gen_1": {
        job: "first_draft_load",
        versionId: "v1",
        finishedAt: done,
        at: expect.any(Number),
      },
    });
    // A read before the load exists, and one of another version's loads.
    a.jobSeen("load", []);
    a.jobSeen("load", [
      { id: "load_v3", versionId: "v3", status: "ready", createdAt: soon },
    ]);
    // Newest first: the oldest of its version's made with the draft is the
    // draft's, which may have ended already.
    a.jobSeen("load", [
      {
        id: "load_later",
        versionId: "v1",
        status: "writing",
        createdAt: later,
      },
      { id: "load_first", versionId: "v1", status: "partial", createdAt: soon },
    ]);
    a.jobSeen("load", [
      { id: "load_later", versionId: "v1", status: "ready", createdAt: later },
      { id: "load_first", versionId: "v1", status: "partial", createdAt: soon },
    ]);
    expect(sent()).toEqual([
      ["generation_started", { source: "ai" }],
      ["generation_started", { source: "ai" }],
      ["generation_started", { source: "ai" }],
      ["generation_succeeded", { source: "ai" }],
      ["generation_succeeded", { source: "ai" }],
      ["generation_succeeded", { source: "ai" }],
      ["load_started", { staged: false }],
      ["load_ready", { status: "partial" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("drops a first draft's entry once its version's loads hold none made with it", async () => {
    const a = await load();
    local.values.set(
      PENDING,
      JSON.stringify({
        "first-draft:gen_1": {
          job: "first_draft_load",
          versionId: "v1",
          finishedAt: "2026-12-01T09:00:00.000Z",
          at: Date.now(),
        },
        "first-draft:gen_2": {
          job: "first_draft_load",
          versionId: "v2",
          finishedAt: "not a time",
          at: Date.now(),
        },
      }),
    );
    // The backend queued none (a load would refuse the draft, or the month
    // was spent): a load of the version made later is someone else's.
    a.jobSeen("load", [
      {
        id: "load_1",
        versionId: "v1",
        status: "writing",
        createdAt: "2026-12-01T09:02:01.000Z",
      },
      {
        id: "load_2",
        versionId: "v2",
        status: "writing",
        createdAt: "2026-12-01T09:00:00.000Z",
      },
    ]);
    a.jobSeen("load", [
      { id: "load_1", versionId: "v1", status: "ready" },
      { id: "load_2", versionId: "v2", status: "ready" },
    ]);
    expect(sent()).toEqual([]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("takes up a first draft's load only once, keeping one this browser started itself", async () => {
    const a = await load();
    a.jobStarted({ job: "load" }, "load_1");
    local.values.set(
      PENDING,
      JSON.stringify({
        ...JSON.parse(local.values.get(PENDING)!),
        "first-draft:gen_1": {
          job: "first_draft_load",
          versionId: "v1",
          finishedAt: "2026-12-01T09:00:00.000Z",
          at: Date.now(),
        },
      }),
    );
    a.jobSeen("load", [
      {
        id: "load_1",
        versionId: "v1",
        status: "writing",
        createdAt: "2026-12-01T09:00:01.000Z",
      },
    ]);
    expect(Object.keys(JSON.parse(local.values.get(PENDING)!))).toEqual([
      "load_1",
    ]);
    a.jobSeen("load", [{ id: "load_1", versionId: "v1", status: "ready" }]);
    expect(sent()).toEqual([
      ["load_started", { staged: false }],
      ["load_ready", { status: "ready" }],
    ]);
  });

  it("reports a generation that asks, then its end once answered here; a cancel ends it quietly", async () => {
    const a = await load();
    a.jobStarted({ job: "generation", source: "ai" }, "gen_1");
    a.jobStarted({ job: "generation", source: "ai" }, "gen_2");
    a.jobSeen("generation", [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT" },
      { id: "gen_2", status: "ONTOLOGY_GENERATION_STATUS_CANCELLED" },
    ]);
    // Answered: remembered again, with no second start.
    a.jobStarted({ job: "generation", source: "ai" }, "gen_1", false);
    a.jobSeen("generation", [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
    ]);
    expect(sent()).toEqual([
      ["generation_started", { source: "ai" }],
      ["generation_started", { source: "ai" }],
      ["generation_needs_input", { source: "ai" }],
      ["generation_succeeded", { source: "ai" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reports a revision's start and end with its mode, apart from generations", async () => {
    const a = await load();
    a.jobStarted({ job: "revision", mode: "preview" }, "rev_1");
    a.jobStarted({ job: "revision", mode: "save" }, "rev_2");
    a.jobStarted({ job: "revision", mode: "save" }, "rev_3");
    // Revisions are generations: a read of them sees both kinds.
    const seen = [
      { id: "rev_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
      { id: "rev_2", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
      { id: "rev_3", status: "ONTOLOGY_GENERATION_STATUS_FAILED" },
    ] as const;
    a.jobSeen("generation", seen);
    a.jobSeen("revision", seen);
    a.jobSeen("revision", seen);
    expect(sent()).toEqual([
      ["revision_started", { mode: "preview" }],
      ["revision_started", { mode: "save" }],
      ["revision_started", { mode: "save" }],
      ["revision_succeeded", { mode: "preview" }],
      ["revision_succeeded", { mode: "save" }],
      ["revision_failed", { mode: "save" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reports a split's start and end with its mode and size, apart from revisions", async () => {
    const a = await load();
    a.jobStarted({ job: "split", mode: "preview", subgraphs: "2-9" }, "gen_1");
    a.jobStarted({ job: "split", mode: "save", subgraphs: "2-9" }, "gen_2");
    a.jobStarted({ job: "split", mode: "preview", subgraphs: "1" }, "gen_3");
    a.jobStarted({ job: "revision", mode: "save" }, "gen_4");
    expect(JSON.parse(local.values.get(PENDING)!).gen_1).toMatchObject({
      job: "split",
      mode: "preview",
      subgraphs: "2-9",
    });
    // A split is a generation and a revision: a read of them sees it too.
    const seen = [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
      { id: "gen_2", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
      // A cut the engine refused: its Check failed.
      { id: "gen_3", status: "ONTOLOGY_GENERATION_STATUS_FAILED" },
      { id: "gen_4", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
    ] as const;
    a.jobSeen("generation", seen);
    a.jobSeen("revision", seen);
    a.jobSeen("split", seen);
    a.jobSeen("split", seen);
    expect(sent()).toEqual([
      ["split_started", { mode: "preview", subgraphs: "2-9" }],
      ["split_started", { mode: "save", subgraphs: "2-9" }],
      ["split_started", { mode: "preview", subgraphs: "1" }],
      ["revision_started", { mode: "save" }],
      ["revision_succeeded", { mode: "save" }],
      ["split_succeeded", { mode: "preview", subgraphs: "2-9" }],
      ["split_succeeded", { mode: "save", subgraphs: "2-9" }],
      ["split_failed", { mode: "preview", subgraphs: "1" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reports a proposal's end by its kind, never its start, and none when cancelled", async () => {
    const a = await load();
    a.jobStarted({ job: "proposal", kind: "plan" }, "gen_1", false);
    a.jobStarted({ job: "proposal", kind: "split" }, "gen_2", false);
    a.jobStarted({ job: "proposal", kind: "plan" }, "gen_3", false);
    // A proposal is a generation: the other kinds' reads leave it alone.
    const seen = [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
      { id: "gen_2", status: "ONTOLOGY_GENERATION_STATUS_FAILED" },
      { id: "gen_3", status: "ONTOLOGY_GENERATION_STATUS_CANCELLED" },
    ] as const;
    a.jobSeen("generation", seen);
    a.jobSeen("step", seen);
    a.jobSeen("proposal", seen);
    a.jobSeen("proposal", seen);
    expect(sent()).toEqual([
      ["plan_proposal_ended", { kind: "plan", status: "succeeded" }],
      ["plan_proposal_ended", { kind: "split", status: "failed" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reports a plan's run holding with its reason and done, once each, as reads see them", async () => {
    const a = await load();
    a.jobStarted({ job: "plan" }, "plan_1", false);
    a.jobStarted({ job: "plan" }, "plan_2", false);
    a.jobStarted({ job: "plan" }, "plan_3", false);
    a.jobStarted({ job: "plan" }, "plan_4", false);
    a.jobSeen("plan", [
      { id: "plan_1", status: "running" },
      { id: "plan_2", status: "holding", holdReason: "review" },
      // A hold without its reason reports nothing.
      { id: "plan_4", status: "holding", holdReason: "" },
    ]);
    a.jobSeen("plan", [
      { id: "plan_1", status: "done" },
      { id: "plan_2", status: "holding", holdReason: "review" },
      { id: "plan_3", status: "cancelled" },
    ]);
    // Continued here, it is followed again, to its next hold.
    a.jobStarted({ job: "plan" }, "plan_2", false);
    a.jobSeen("plan", [
      { id: "plan_2", status: "holding", holdReason: "ceiling" },
    ]);
    expect(sent()).toEqual([
      ["plan_held", { reason: "review" }],
      ["plan_done", undefined],
      ["plan_held", { reason: "ceiling" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reports a plan's step by its mode, read back checked, once it ends", async () => {
    const a = await load();
    a.jobStarted({ job: "step", mode: "redraft" }, "gen_1", false);
    a.jobStarted({ job: "step", mode: "exports" }, "gen_2", false);
    a.jobStarted({ job: "step", mode: "draft" }, "gen_3", false);
    a.jobStarted({ job: "step", mode: "continue" }, "gen_4", false);
    a.jobStarted({ job: "step", mode: "draft" }, "gen_5", false);
    const kept = JSON.parse(local.values.get(PENDING)!);
    local.values.set(
      PENDING,
      JSON.stringify({ ...kept, gen_5: { ...kept.gen_5, mode: "sales" } }),
    );
    a.jobSeen("step", [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
      { id: "gen_2", status: "ONTOLOGY_GENERATION_STATUS_FAILED" },
      { id: "gen_3", status: "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT" },
      { id: "gen_4", status: "ONTOLOGY_GENERATION_STATUS_CANCELLED" },
      { id: "gen_5", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
    ]);
    expect(sent()).toEqual([
      ["plan_step_ended", { mode: "redraft", status: "succeeded" }],
      ["plan_step_ended", { mode: "exports", status: "failed" }],
      ["plan_step_ended", { mode: "draft", status: "needs_input" }],
      // A tampered mode reads as a draft.
      ["plan_step_ended", { mode: "draft", status: "succeeded" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reads a pending proposal's kind back checked: anything but a split is a plan", async () => {
    const a = await load();
    a.jobStarted({ job: "proposal", kind: "split" }, "gen_1", false);
    const kept = JSON.parse(local.values.get(PENDING)!);
    local.values.set(
      PENDING,
      JSON.stringify({ gen_1: { ...kept.gen_1, kind: "both" } }),
    );
    a.jobSeen("proposal", [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
    ]);
    expect(sent()).toEqual([
      ["plan_proposal_ended", { kind: "plan", status: "succeeded" }],
    ]);
  });

  it("reads a pending split back checked: a tampered size is 0, a tampered mode a save", async () => {
    const a = await load();
    a.jobStarted({ job: "split", mode: "preview", subgraphs: "2-9" }, "gen_1");
    a.jobStarted({ job: "split", mode: "preview", subgraphs: "2-9" }, "gen_2");
    const kept = JSON.parse(local.values.get(PENDING)!);
    local.values.set(
      PENDING,
      JSON.stringify({
        ...kept,
        gen_1: { ...kept.gen_1, subgraphs: "billing, core and usage" },
        gen_2: { ...kept.gen_2, subgraphs: ["2-9"], mode: "sideways" },
      }),
    );
    sdk.track.mockClear();
    a.jobSeen("split", [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
      { id: "gen_2", status: "ONTOLOGY_GENERATION_STATUS_FAILED" },
    ]);
    expect(sent()).toEqual([
      ["split_succeeded", { mode: "preview", subgraphs: "0" }],
      ["split_failed", { mode: "save", subgraphs: "0" }],
    ]);
  });

  it("reports a ready or partial load, and a failed one with why", async () => {
    const a = await load();
    const ids = ["load_1", "load_2", "load_3", "load_4", "load_5", "load_6"];
    for (const id of ids) a.jobStarted({ job: "load" }, id);
    a.jobSeen("load", [
      { id: "load_1", status: "ready" },
      { id: "load_2", status: "partial" },
      { id: "load_3", status: "failed", jobs: [{ status: "failed" }] },
      // Its newest job says why.
      {
        id: "load_4",
        status: "failed",
        jobs: [{ status: "budget_exhausted" }, { status: "succeeded" }],
      },
      {
        id: "load_5",
        status: "failed",
        jobs: [
          {
            status: "failed",
            error: "its tables were synced again while this load was written",
          },
        ],
      },
      {
        id: "load_6",
        status: "failed",
        jobs: [
          {
            status: "failed",
            error:
              "queries are paused: the workspace has no active plan; choose a plan to resume (gave up after 5 attempts)",
          },
        ],
      },
    ]);
    expect(sent().slice(ids.length)).toEqual([
      ["load_ready", { status: "ready" }],
      ["load_ready", { status: "partial" }],
      ["load_failed", { reason: "error" }],
      ["load_failed", { reason: "budget" }],
      ["load_failed", { reason: "sources_changed" }],
      ["load_failed", { reason: "billing_paused" }],
    ]);
    a.jobSeen("load", [{ id: "load_3", status: "ready" }]);
    expect(sent()).toHaveLength(ids.length + 6);
  });

  it("forgets a load cancelled while it was written, reporting no end", async () => {
    const a = await load();
    a.jobStarted({ job: "load" }, "load_c");
    a.jobSeen("load", [{ id: "load_c", status: "writing" }]);
    expect(local.values.has(PENDING)).toBe(true);
    a.jobSeen("load", [{ id: "load_c", status: "deleting" }]);
    expect(sent()).toEqual([["load_started", { staged: false }]]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reports the sample's load and first answer once, timed by Helix, from any later read", async () => {
    const a = await load();
    const since = "2026-11-24T10:00:00Z";
    a.jobStarted({ job: "load", sample: { since } }, "load_s");
    a.jobStarted({ job: "question", sample: { since } }, "q_s");
    a.jobStarted({ job: "question", sample: {} }, "q_t");
    // The tour's other questions aren't the sample's.
    a.jobStarted({ job: "question" }, "q_o");
    // A later visit, after a reload: only what storage kept.
    const b = await (async () => {
      const kept = local.values.get(PENDING)!;
      const next = await load();
      local.values.set(PENDING, kept);
      return next;
    })();
    sdk.track.mockClear();
    const ready = {
      id: "load_s",
      status: "ready" as const,
      createdAt: "2026-11-24T10:01:00Z",
      finishedAt: "2026-11-24T10:06:00Z",
      jobs: [
        {
          kind: "load",
          createdAt: "2026-11-24T10:01:00Z",
          startedAt: "2026-11-24T10:01:02Z",
        },
      ],
    };
    b.jobSeen("load", [{ id: "load_s", status: "writing" }]);
    b.jobSeen("load", [ready]);
    b.jobSeen("load", [ready]);
    b.jobSeen("question", [
      {
        id: "q_s",
        status: "answered",
        createdAt: "2026-11-24T10:06:10Z",
        finishedAt: "2026-11-24T10:06:40Z",
      },
      { id: "q_t", status: "cannot_answer" },
      { id: "q_o", status: "answered" },
    ]);
    b.jobSeen("question", [{ id: "q_s", status: "answered" }]);
    expect(sent()).toEqual([
      ["load_ready", { status: "ready" }],
      [
        "sample_loaded",
        { seconds: 300, queued_seconds: 2, total_seconds: 360 },
      ],
      ["question_ended", { status: "answered", via: "site" }],
      ["question_answered", { via: "site" }],
      ["sample_answered", { seconds: 30, total_seconds: 400 }],
      ["question_ended", { status: "cannot_answer", via: "site" }],
      ["question_unanswered", { status: "cannot_answer", via: "site" }],
      ["sample_answered", { seconds: undefined, total_seconds: undefined }],
      ["question_ended", { status: "answered", via: "site" }],
      ["question_answered", { via: "site" }],
    ]);
  });

  it("reads the sample's mark from storage without trusting it", async () => {
    const a = await load();
    local.values.set(
      PENDING,
      JSON.stringify({
        l1: { job: "load", sample: { since: 7 }, at: Date.now() },
        l2: { job: "load", sample: "yes", at: Date.now() },
        q1: { job: "question", sample: null, at: Date.now() },
      }),
    );
    a.jobSeen("load", [
      { id: "l1", status: "partial", finishedAt: "2026-11-24T10:06:00Z" },
      { id: "l2", status: "ready" },
    ]);
    a.jobSeen("question", [{ id: "q1", status: "failed" }]);
    expect(sent()).toEqual([
      ["load_ready", { status: "partial" }],
      [
        "sample_loaded",
        {
          seconds: undefined,
          queued_seconds: undefined,
          total_seconds: undefined,
        },
      ],
      ["load_ready", { status: "ready" }],
      ["question_unanswered", { status: "failed", via: "site" }],
    ]);
  });

  it("reports a question's end, answered or not, and nothing for a cancelled one", async () => {
    const a = await load();
    a.jobStarted({ job: "question" }, "q_1");
    a.jobStarted({ job: "question" }, "q_2");
    a.jobSeen("question", [
      { id: "q_1", status: "queued" },
      { id: "q_2", status: "cannot_answer" },
    ]);
    a.jobSeen("question", [{ id: "q_1", status: "answered" }]);
    a.jobStarted({ job: "question" }, "q_3");
    a.jobStarted({ job: "question" }, "q_4");
    a.jobSeen("question", [
      { id: "q_3", status: "failed" },
      { id: "q_4", status: "cancelled" },
    ]);
    expect(sent()).toEqual([
      ["question_asked", { via: "site" }],
      ["question_asked", { via: "site" }],
      ["question_ended", { status: "cannot_answer", via: "site" }],
      ["question_unanswered", { status: "cannot_answer", via: "site" }],
      ["question_ended", { status: "answered", via: "site" }],
      ["question_answered", { via: "site" }],
      ["question_asked", { via: "site" }],
      ["question_asked", { via: "site" }],
      ["question_unanswered", { status: "failed", via: "site" }],
    ]);
  });

  it.each([
    "uncovered",
    "after_as_of",
    "undeclared_relation",
    "undeclared_property",
    "absent",
    "not_opened",
  ])("reports only the known gap kind %s", async (kind) => {
    const a = await load();
    a.jobStarted({ job: "question" }, "q_kind");
    a.jobSeen("question", [
      {
        id: "q_kind",
        status: "cannot_answer",
        resultJson: JSON.stringify({
          status: "cannot_answer",
          kind,
          reason: "private text",
          gap: "private gap",
        }),
      },
    ]);
    expect(sent().at(-1)).toEqual([
      "question_unanswered",
      { status: "cannot_answer", kind, via: "site" },
    ]);
    a.jobSeen("question", [
      {
        id: "q_kind",
        status: "cannot_answer",
        resultJson: JSON.stringify({ status: "cannot_answer", kind }),
      },
    ]);
    expect(sent()).toHaveLength(3);
  });

  it.each([
    "",
    "broken",
    "null",
    "[]",
    '{"status":"cannot_answer","kind":"private text"}',
    '{"status":"answered","kind":"absent"}',
    '{"status":"cannot_answer","kind":null}',
  ])("does not send untrusted gap text (%s)", async (resultJson) => {
    const a = await load();
    a.jobStarted({ job: "question" }, "q_unknown");
    a.jobSeen("question", [
      { id: "q_unknown", status: "cannot_answer", resultJson },
    ]);
    expect(sent().at(-1)).toEqual([
      "question_unanswered",
      { status: "cannot_answer", via: "site" },
    ]);
  });

  it("reports a sync's start, and its end with the connector's kind", async () => {
    const a = await load();
    a.jobStarted({ job: "sync", from: "connection" }, "sync_1");
    a.jobStarted({ job: "sync", from: "created" }, "sync_2");
    a.jobSeen("sync", [
      { id: "sync_1", status: "CONNECTOR_SYNC_STATUS_RUNNING", kind: "stripe" },
      { id: "sync_2", status: "CONNECTOR_SYNC_STATUS_FAILED", kind: "other" },
    ]);
    a.jobSeen("sync", [
      null,
      {
        id: "sync_1",
        status: "CONNECTOR_SYNC_STATUS_SUCCEEDED",
        kind: "stripe",
      },
    ]);
    expect(sent()).toEqual([
      ["connector_sync_started", { from: "connection" }],
      ["connector_sync_started", { from: "created" }],
      ["connector_sync_failed", { kind: "other" }],
      ["connector_synced", { kind: "stripe" }],
    ]);
  });

  it("reports a file read that failed, with its format and why", async () => {
    const a = await load();
    for (const id of ["d_1", "d_2", "d_3", "d_4"])
      a.jobStarted({ job: "read" }, id);
    a.jobSeen("read", [
      {
        id: "d_1",
        status: "FOUNDRY_FILE_READ_STATE_READY",
        format: "text/csv",
      },
      {
        id: "d_2",
        status: "FOUNDRY_FILE_READ_STATE_FAILED",
        format: "application/pdf",
        code: "unsupported",
      },
      {
        id: "d_3",
        status: "FOUNDRY_FILE_READ_STATE_FAILED",
        code: "too_large",
      },
      {
        id: "d_4",
        status: "FOUNDRY_FILE_READ_STATE_FAILED",
        format: "text/csv",
        code: "storage",
      },
    ]);
    // A read's start is its upload's event.
    expect(sent()).toEqual([
      [
        "document_read_failed",
        { format: "application/pdf", reason: "unsupported" },
      ],
      ["document_read_failed", { reason: "too_large" }],
      ["document_read_failed", { format: "text/csv", reason: "error" }],
    ]);
    expect(local.values.has(PENDING)).toBe(false);
  });

  it("reports only jobs started here, as the job they were started as", async () => {
    const a = await load();
    a.jobStarted({ job: "load" }, "x_1");
    a.jobSeen("question", [{ id: "x_1", status: "answered" }]);
    a.jobSeen("load", [
      { id: "someone_elses", status: "ready" },
      undefined,
      null,
      { status: "ready" },
      { id: "x_1" },
    ]);
    expect(sent()).toEqual([["load_started", { staged: false }]]);
    a.jobSeen("load", [{ id: "x_1", status: "ready" }]);
    expect(sent()).toHaveLength(2);
  });

  it("ignores a job without an id", async () => {
    const a = await load();
    a.jobStarted({ job: "load" }, undefined);
    expect(sent()).toEqual([]);
  });

  it("reports a job that ends after a reload", async () => {
    const first = await load();
    first.jobStarted({ job: "generation", source: "ai" }, "gen_1");
    const kept = local.values.get(PENDING)!;
    const second = await load();
    local.values.set(PENDING, kept);
    second.jobSeen("generation", [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
    ]);
    expect(sent().at(-1)).toEqual(["generation_succeeded", { source: "ai" }]);
  });

  it("drops jobs a week old unreported", async () => {
    vi.useFakeTimers();
    const a = await load();
    a.jobStarted({ job: "load" }, "old");
    vi.advanceTimersByTime(8 * 24 * 60 * 60 * 1000);
    a.jobStarted({ job: "load" }, "new");
    expect(Object.keys(JSON.parse(local.values.get(PENDING)!))).toEqual([
      "new",
    ]);
  });

  it("reads what storage holds without trusting it", async () => {
    const a = await load();
    local.values.set(PENDING, "not json");
    a.jobSeen("load", [{ id: "load_1", status: "ready" }]);
    local.values.set(PENDING, "null");
    a.jobStarted({ job: "load" }, "load_1");
    // Entries that aren't jobs are dropped, never read.
    local.values.set(
      PENDING,
      JSON.stringify({
        a: null,
        b: 5,
        c: { job: "load" },
        d: [],
        "first-draft:g": { job: "first_draft_load", versionId: 7 },
      }),
    );
    a.jobSeen("load", [{ id: "a", versionId: "7", status: "ready" }]);
    a.jobStarted({ job: "load" }, "load_2");
    expect(Object.keys(JSON.parse(local.values.get(PENDING)!))).toEqual([
      "load_2",
    ]);
    // A source or mode that isn't one of its words reads as the agent's, or
    // a save.
    local.values.set(
      PENDING,
      JSON.stringify({
        gen_1: { job: "generation", source: "<b>", at: Date.now() },
        rev_1: { job: "revision", mode: "<b>", at: Date.now() },
      }),
    );
    a.jobSeen("generation", [
      { id: "gen_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
    ]);
    a.jobSeen("revision", [
      { id: "rev_1", status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" },
    ]);
    expect(sent()).toEqual([
      ["load_started", { staged: false }],
      ["load_started", { staged: false }],
      ["generation_succeeded", { source: "ai" }],
      ["revision_succeeded", { mode: "save" }],
    ]);
  });

  it("still reports the start when storage is blocked", async () => {
    const a = await load("client-test", true);
    a.jobStarted({ job: "question" }, "q_1");
    a.jobSeen("question", [{ id: "q_1", status: "answered" }]);
    expect(sent()).toEqual([["question_asked", { via: "site" }]]);
  });
});

describe("sizeBucket", () => {
  it("puts a count in its bucket, at each edge", async () => {
    const { sizeBucket } = await load();
    expect(
      [0, 1, 2, 9, 10, 49, 50, 199, 200, 5000].map((n) => sizeBucket(n)),
    ).toEqual([
      "0",
      "1",
      "2-9",
      "2-9",
      "10-49",
      "10-49",
      "50-199",
      "50-199",
      "200+",
      "200+",
    ]);
  });
});

describe("withoutTitle", () => {
  it("drops the page title from page views, and from page exits", async () => {
    vi.resetModules();
    const { withoutTitle } = await import("@/web/telemetry");
    const event = { name: "screen_view", path: "/ask/*", title: "Q · Foundry" };
    expect(withoutTitle(event)).toBe(true);
    expect(event).toEqual({ name: "screen_view", path: "/ask/*" });
    expect(sdk.setGlobalProperties).toHaveBeenCalledWith({ title: undefined });
  });
});

describe("TRACKER", () => {
  it("records everything, replays with the tracker's path masks", async () => {
    vi.stubEnv("NEXT_PUBLIC_DATABUDDY_CLIENT_ID", "client-test");
    vi.resetModules();
    const { TRACKER, withoutTitle } = await import("@/web/telemetry");
    const { MASK_PATTERNS } = await import("@/shared/usage");
    // replay.js masks the URLs it records with the tracker's maskPatterns.
    expect(TRACKER).toEqual({
      clientId: "client-test",
      maskPatterns: MASK_PATTERNS,
      filter: withoutTitle,
      trackWebVitals: true,
      trackErrors: true,
      trackOutgoingLinks: true,
      trackInteractions: true,
      replay: true,
    });
  });

  it("loads the SDK's own tracker and recorder, checked by SRI", async () => {
    vi.stubEnv("NEXT_PUBLIC_DATABUDDY_CLIENT_ID", "client-test");
    vi.resetModules();
    const { TRACKER } = await import("@/web/telemetry");
    const { createScript, createReplayScript } =
      await vi.importActual<typeof import("@databuddy/sdk")>("@databuddy/sdk");
    vi.stubGlobal("window", {});
    vi.stubGlobal("document", {
      querySelector: () => null,
      createElement: () => ({ setAttribute: () => {} }),
    });
    // Each SDK release pins its scripts' date-versioned URLs and SHA-384
    // hashes, so a change on Databuddy's CDN can't run here; a `scriptUrl`
    // in TRACKER would load bytes nothing checks.
    for (const script of [createScript(TRACKER), createReplayScript(TRACKER)])
      expect(script).toMatchObject({
        src: expect.stringMatching(
          /^https:\/\/cdn\.databuddy\.cc\/(databuddy|replay)\.\d{4}-\d{2}-\d{2}\.\d+\.js$/,
        ),
        integrity: expect.stringMatching(/^sha384-[A-Za-z0-9+/]{64}$/),
        crossOrigin: "anonymous",
      });
  });
});

describe("Helix's own people", () => {
  it("are never identified, and their browser stops sending", async () => {
    const a = await load();
    const optOut = vi.fn();
    vi.stubGlobal("window", { databuddyOptOut: optOut });
    a.identifyUser("user_1", { email: "Ada@Helix-DB.com", name: "Ada" });
    expect(sdk.identify).not.toHaveBeenCalled();
    expect(optOut).toHaveBeenCalledOnce();
    expect(a.trackingAllowed("")).toBe(false);
    // A customer on a look-alike domain is identified.
    a.identifyUser("user_2", { email: "bo@nothelix-db.com" });
    expect(sdk.identify).toHaveBeenCalledWith("user_2", {
      email: "bo@nothelix-db.com",
    });
  });

  it("are marked by ?internal=1 on any page, and unmarked by ?internal=0", async () => {
    const a = await load();
    expect(a.trackingAllowed("")).toBe(true);
    expect(a.trackingAllowed("?internal=1")).toBe(false);
    expect(a.trackingAllowed("?workspace=ws_1")).toBe(false);
    local.values.set("databuddy_opt_out", "true");
    expect(a.trackingAllowed("?internal=0")).toBe(true);
    // Unmarking undoes the tracker's own opt-out, which marking set.
    expect(local.values.has("databuddy_opt_out")).toBe(false);
    expect(a.trackingAllowed("")).toBe(true);
  });

  it("can't be told apart with storage blocked: the browser is tracked", async () => {
    const a = await load("client-test", true);
    expect(a.trackingAllowed("?internal=1")).toBe(true);
  });
});

describe("a local install", () => {
  /**
   * analytics.ts in a local install's image, its page at `pathname`, and
   * what the page posts to its site (./local-usage.ts): Databuddy's tracker
   * sends nothing from localhost.
   */
  const loadLocal = async (blocked = false) => {
    vi.stubEnv("NEXT_PUBLIC_FOUNDRY_MODE", "local");
    const a = await load("client-local", blocked);
    const usage = await import("@/web/local-usage");
    const posts: { url: string; init: RequestInit; body: UsageBatch }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init: RequestInit) => {
        posts.push({ url, init, body: JSON.parse(init.body as string) });
        return new Response(null, { status: 204 });
      }),
    );
    const hidden: (() => void)[] = [];
    vi.stubGlobal("addEventListener", (type: string, listener: () => void) => {
      if (type === "pagehide") hidden.push(listener);
    });
    return { a, usage, posts, hide: () => hidden.forEach((h) => h()) };
  };
  const at = (pathname: string) =>
    vi.stubGlobal("location", { origin: "http://localhost:3000", pathname });
  const names = (posts: { body: UsageBatch }[]) =>
    posts.map((post) => post.body.events.map((event) => event.name));
  const ACME = {
    id: "ws_1",
    slug: "acme",
    name: "Acme",
    role: "owner",
  } as const;

  it("identifies no one, tags events with the workspace's id alone, and never calls the SDK", async () => {
    const { a, usage, posts } = await loadLocal();
    a.identifyUser("user_1", { email: "ada@example.com", name: "Ada" });
    a.workspaceOpened(ACME);
    a.trackEvent("onboarding_shown");
    a.pageCrashed(new Error("contract_42.pdf failed"), false);
    usage.start();
    // Exactly these: no email, name, slug, role or owner, and no error text.
    expect(
      posts
        .flatMap((post) => post.body.events)
        .map(({ name, properties }) => ({ name, properties })),
    ).toEqual([
      { name: "onboarding_shown", properties: { workspace_id: "ws_1" } },
      {
        name: "page_crashed",
        properties: { workspace_id: "ws_1", cause: "error" },
      },
    ]);
    for (const call of [
      sdk.track,
      sdk.identify,
      sdk.setGlobalProperties,
      sdk.trackError,
      sdk.clearProfile,
    ])
      expect(call).not.toHaveBeenCalled();
  });

  it("holds events until its site says yes, then posts them as the contract reads them", async () => {
    const { a, usage, posts } = await loadLocal();
    at("/ontology/ont_1/loads/load_2");
    a.pageViewed();
    expect(posts).toEqual([]);
    usage.start();
    expect(posts).toHaveLength(1);
    expect(posts[0].url).toBe("/telemetry");
    expect(posts[0].init).toMatchObject({ method: "POST", keepalive: true });
    expect(parseUsageBatch(posts[0].body)).toEqual(posts[0].body);
    expect(posts[0].body).toEqual({
      visitor: local.values.get("foundry.usage.visitor"),
      session: session.values.get("foundry.usage.session"),
      events: [
        {
          id: expect.any(String),
          name: "page_viewed",
          properties: {},
          path: "/ontology/*/loads/*",
          at: expect.any(Number),
        },
      ],
    });
    // The visitor and session stay; each event is new.
    a.pageViewed();
    usage.flush();
    expect(posts[1].body.visitor).toBe(posts[0].body.visitor);
    expect(posts[1].body.session).toBe(posts[0].body.session);
    expect(posts[1].body.events[0].id).not.toBe(posts[0].body.events[0].id);
  });

  it("posts 2 s after the first event, at once from 20, and when the page is hidden", async () => {
    vi.useFakeTimers();
    const { a, usage, posts, hide } = await loadLocal();
    usage.start();
    a.trackEvent("onboarding_shown");
    a.trackEvent("onboarding_shown");
    expect(posts).toEqual([]);
    vi.advanceTimersByTime(2000);
    expect(names(posts)).toEqual([["onboarding_shown", "onboarding_shown"]]);
    for (let i = 0; i < 20; i++) a.trackEvent("onboarding_shown");
    expect(posts).toHaveLength(2);
    expect(posts[1].body.events).toHaveLength(20);
    a.pageViewed();
    hide();
    expect(names(posts)[2]).toEqual(["page_viewed"]);
    vi.advanceTimersByTime(2000);
    expect(posts).toHaveLength(3);
  });

  it("posts an event before the page leaves at once, its path masked", async () => {
    const { a, usage, posts } = await loadLocal();
    usage.start();
    await a.trackBeforeLeavingAt("/data/connections/conn_1", "signed_out");
    expect(posts[0].body.events).toMatchObject([
      { name: "signed_out", path: "/data/connections/*" },
    ]);
  });

  it("drops a post its site can't take, and goes on", async () => {
    const { a, usage } = await loadLocal();
    const failing = vi.fn(async () => {
      throw new TypeError("fetch failed");
    });
    vi.stubGlobal("fetch", failing);
    usage.start();
    a.trackEvent("onboarding_shown");
    usage.flush();
    await vi.waitFor(() => expect(failing).toHaveBeenCalledOnce());
    a.trackEvent("onboarding_shown");
    usage.flush();
    expect(failing).toHaveBeenCalledTimes(2);
  });

  it("keeps at most a post's worth while its site hasn't said", async () => {
    const { a, usage, posts } = await loadLocal();
    for (let i = 0; i < 60; i++) a.trackEvent("onboarding_shown");
    usage.start();
    expect(posts.map((post) => post.body.events.length)).toEqual([50]);
  });

  it("sends and keeps nothing once its owner turned reporting off", async () => {
    const { a, usage, posts } = await loadLocal();
    a.trackEvent("onboarding_shown");
    a.stopSending();
    usage.start();
    a.trackEvent("onboarding_shown");
    a.pageViewed();
    usage.flush();
    expect(posts).toEqual([]);
    expect(local.values.size).toBe(0);
    expect(session.values.size).toBe(0);
  });

  it("keeps the visitor and session an earlier page of the browser made", async () => {
    const { a, usage, posts } = await loadLocal();
    local.values.set("foundry.usage.visitor", "visitor-1");
    session.values.set("foundry.usage.session", "session-1");
    usage.start();
    a.trackEvent("onboarding_shown");
    usage.flush();
    expect(posts[0].body).toMatchObject({
      visitor: "visitor-1",
      session: "session-1",
    });
  });

  it("names its visitor and session for the page alone with storage blocked", async () => {
    const { a, usage, posts } = await loadLocal(true);
    usage.start();
    a.trackEvent("onboarding_shown");
    usage.flush();
    expect(posts[0].body.visitor).toMatch(/^[0-9a-f-]{36}$/);
    expect(posts[0].body.session).toMatch(/^[0-9a-f-]{36}$/);
  });

  it.each([
    [{ doNotTrack: "1" }, true],
    [{ globalPrivacyControl: true }, true],
    [{ doNotTrack: "0", globalPrivacyControl: false }, false],
    [{ doNotTrack: null }, false],
    [{}, false],
  ])(
    "reads a browser of %o as asking not to be tracked: %s",
    async (browser, opted) => {
      const { usage } = await loadLocal();
      expect(usage.optedOut(browser)).toBe(opted);
    },
  );

  it("is the hosted tracker's to count page views on the hosted site", async () => {
    const a = await load();
    a.pageViewed();
    expect(sent()).toEqual([]);
  });
});

describe("stopSending", () => {
  it("sends and keeps nothing once the browser won't load the tracker", async () => {
    const a = await load();
    a.stopSending();
    a.trackEvent("onboarding_shown");
    a.jobStarted({ job: "load" }, "load_1");
    a.identifyUser("user_1", { email: "ada@example.com" });
    a.workspaceOpened({
      id: "ws_1",
      slug: "acme",
      name: "Acme",
      role: "owner",
    });
    await a.signInStarted("github");
    expect(sent()).toEqual([]);
    expect(sdk.identify).not.toHaveBeenCalled();
    expect(sdk.setGlobalProperties).not.toHaveBeenCalled();
    expect(local.values.size).toBe(0);
    expect(session.values.size).toBe(0);
  });
});
