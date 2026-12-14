import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { mkdtemp, readFile, readdir, stat, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, before, beforeEach, describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import {
  CLAUDE_DEFAULT,
  checkAccount,
  claudeAccount,
  claudeModels,
} from "../src/account.ts";
import { claudeCli, cliEnv, failureOf, keyWarning } from "../src/claude.ts";
import {
  configPath,
  forgetThread,
  listThreads,
  loadPaired,
  savePaired,
  threadDir,
  type Sessions,
} from "../src/config.ts";
import { doctor } from "../src/doctor.ts";
import { findCli } from "../src/find.ts";
import { Foundry, FoundryError } from "../src/foundry.ts";
import {
  command,
  install,
  launchdPlist,
  plan,
  systemdUnit,
} from "../src/install.ts";
import { runTurn, serve, sweep, type RunOptions } from "../src/run.ts";
import { MAX_MODELS, offered, promptText } from "../src/runtime.ts";
import { VERSION, invoke } from "../src/version.ts";
import { CLAIM, FakeFoundry, claimPath, turn } from "./fake-foundry.ts";

const FAKE_CLAUDE = fileURLToPath(
  new URL("./fake-claude.mjs", import.meta.url),
);
const FAKE_CODEX = fileURLToPath(new URL("./fake-codex.mjs", import.meta.url));

// The SDK warns that allowedTools shadows canUseTool, kept on purpose (as the CLI does).
process.removeAllListeners("warning");

let foundry: FakeFoundry;
let dir: string;
let env: NodeJS.ProcessEnv;
let log: string;
/** Claude Code's sessions, as the fake keeps them: by working directory. */
let kept: Map<string, string[]>;
const sessions: Sessions = {
  async list(dir) {
    return kept.get(dir) ?? [];
  },
  async delete(id, dir) {
    const left = (kept.get(dir) ?? []).filter((s) => s !== id);
    if (left.length === (kept.get(dir) ?? []).length)
      throw new Error(`no session ${id}`);
    kept.set(dir, left);
  },
};

before(async () => {
  foundry = await new FakeFoundry().start();
});
after(() => foundry.stop());
beforeEach(async () => {
  foundry.calls = [];
  foundry.queue = [];
  foundry.lost.clear();
  foundry.deleted.clear();
  foundry.overtime.clear();
  foundry.revoked = false;
  foundry.helloRefusals = [];
  kept = new Map();
  dir = await mkdtemp(join(tmpdir(), "agent-host-"));
  log = join(dir, "claude.log");
  env = {
    PATH: process.env.PATH,
    HOME: dir,
    FOUNDRY_AGENT_HOST_CONFIG: join(dir, "config", "agent-host.json"),
    FOUNDRY_AGENT_HOST_STATE: join(dir, "state"),
    FAKE_CLAUDE_LOG: log,
    FAKE_CLAUDE_SCENARIO: "answer",
    // No Codex is found here unless a test names one.
    FOUNDRY_CODEX_PATH: join(dir, "no-codex"),
  };
});

/** What the fake CLI logged, entry by entry. */
async function logged(): Promise<any[]> {
  try {
    return (await readFile(log, "utf8"))
      .trim()
      .split("\n")
      .map((l) => JSON.parse(l));
  } catch {
    return [];
  }
}

/** The loop's options: on the fake Claude Code, or the CLI named. */
function options(
  over: Partial<RunOptions> & { claude?: string } = {},
): RunOptions {
  const { claude = FAKE_CLAUDE, ...rest } = over;
  return {
    foundry: new Foundry(foundry.url, "hxh_token"),
    clis: [claudeCli(claude, env, { sessions })],
    version: VERSION,
    concurrency: 1,
    env,
    deltaMs: 10,
    ...rest,
  };
}

describe("pairing", () => {
  it("keeps the token where only this user reads it", async () => {
    const path = configPath(env);
    assert.equal(await loadPaired(path), undefined);
    const paired = await new Foundry(foundry.url).pair({
      code: "hxp_good",
      name: "Ada's Mac",
      runtimes: ["claude_code"],
      version: VERSION,
      platform: "darwin-arm64",
    });
    await savePaired(
      {
        foundry: foundry.url,
        hostId: paired.host_id,
        name: "Ada's Mac",
        token: paired.token,
      },
      path,
    );
    assert.equal((await stat(path)).mode & 0o777, 0o600);
    assert.deepEqual(await loadPaired(path), {
      foundry: foundry.url,
      hostId: "host-1",
      name: "Ada's Mac",
      token: "hxh_token",
    });
    assert.deepEqual(foundry.sent("/agent-host/pair")[0], {
      code: "hxp_good",
      name: "Ada's Mac",
      runtimes: ["claude_code"],
      version: VERSION,
      platform: "darwin-arm64",
    });

    await writeFile(
      path,
      JSON.stringify({
        foundry: "x",
        hostId: "h",
        name: "n",
        token: "site-token",
      }),
    );
    await assert.rejects(loadPaired(path), /pair again/);
  });

  it("says why Foundry refused", async () => {
    await assert.rejects(
      new Foundry(foundry.url).pair({
        code: "hxp_used",
        name: "x",
        runtimes: ["claude_code"],
        version: VERSION,
        platform: "linux-x64",
      }),
      (e: unknown) =>
        e instanceof FoundryError &&
        e.code === "pairing_invalid" &&
        e.status === 404,
    );
    await assert.rejects(
      new Foundry("http://127.0.0.1:1").hello(["claude_code"], VERSION, []),
      (e: unknown) => e instanceof FoundryError && e.code === "unreachable",
    );
  });

  it("gives each thread a directory of its own, and nothing else", async () => {
    const t = { workspaceId: "ws-1", threadId: "thread-1" };
    const a = await threadDir(t, env);
    assert.equal(a, join(dir, "state", "threads", "ws-1", "thread-1"));
    assert.equal(
      await threadDir(t, env),
      a,
      "the same every turn, so its session resumes",
    );
    await assert.rejects(
      threadDir({ workspaceId: "ws-1", threadId: "../etc" }, env),
    );
    await assert.rejects(
      threadDir({ workspaceId: "..", threadId: "thread-1" }, env),
    );
    assert.deepEqual(await listThreads(env), [t]);
  });

  it("forgets a thread: Claude Code's sessions of it, then its directory", async () => {
    assert.deepEqual(await listThreads(env), [], "none before the first turn");
    const a = { workspaceId: "ws-1", threadId: "thread-a" };
    const b = { workspaceId: "ws-2", threadId: "thread-b" };
    const dirA = await threadDir(a, env);
    const dirB = await threadDir(b, env);
    kept.set(dirA, ["s1", "s2"]);
    kept.set(dirB, ["s3"]);
    await forgetThread(a, [sessions], env);
    assert.deepEqual(kept.get(dirA), []);
    assert.deepEqual(kept.get(dirB), ["s3"], "another thread's stays");
    assert.deepEqual(await listThreads(env), [b]);
    await forgetThread(a, [sessions], env);
  });

  it("forgets a thread with every CLI one failing or not, and keeps it for the next sweep", async () => {
    const a = { workspaceId: "ws-1", threadId: "thread-a" };
    const dirA = await threadDir(a, env);
    kept.set(dirA, ["s1"]);
    const broken: Sessions = {
      list: () => Promise.reject(new Error("Codex exited (1)")),
      delete: () => Promise.resolve(),
    };
    await assert.rejects(
      forgetThread(a, [broken, sessions], env),
      /Codex exited/,
    );
    assert.deepEqual(kept.get(dirA), [], "the other CLI's sessions go");
    assert.deepEqual(
      await listThreads(env),
      [a],
      "the directory stays, so the thread is tried again",
    );
    await forgetThread(a, [sessions], env);
    assert.deepEqual(await listThreads(env), []);
  });
});

describe("a turn on Claude Code", () => {
  it("runs with Foundry's tools alone and reports what the model wrote", async () => {
    // A key in the person's shell reaches the CLI as it is: Claude Code
    // chooses its own sign-in, and the helper restricts none of its methods.
    env.ANTHROPIC_API_KEY = "sk-ant-theirs";
    const outcome = await runTurn(turn(), options());
    assert.equal(outcome, "answered");
    const entries = await logged();
    const start = entries.find((e) => e.argv);
    // Built-in tools off, no setting sources, the person's MCP servers left out, only Foundry's allowed.
    for (const flag of [
      "--tools=",
      "--setting-sources=",
      "--strict-mcp-config",
      "--permission-mode=dontAsk",
      "--allowedTools=mcp__foundry__*",
      "--max-turns=20",
    ]) {
      assert.ok(start.argv.includes(flag), `${flag} in ${start.argv}`);
    }
    assert.ok(
      !start.argv.some((a: string) => a.includes("hxr_")),
      "the turn's token is never in the CLI's argv",
    );
    assert.ok(!start.argv.some((a: string) => a.startsWith("--resume")));
    assert.equal(start.env.ANTHROPIC_API_KEY, "sk-ant-theirs");
    assert.equal(start.env.ENABLE_CLAUDEAI_MCP_SERVERS, "false");
    assert.equal(start.cwd, join(dir, "state", "threads", "ws-1", "thread-1"));
    assert.deepEqual(start.cwdEntries, [], "it runs in an empty directory");

    const init = entries.find((e) => e.in?.request?.subtype === "initialize");
    assert.equal(
      init.in.request.systemPrompt,
      undefined,
      "Claude Code's own system prompt is kept",
    );
    assert.equal(
      init.in.request.appendSystemPrompt,
      "You are the Assistant in Helix Foundry.",
      "Foundry's is appended to it",
    );
    const set = entries.find(
      (e) => e.in?.request?.subtype === "mcp_set_servers",
    );
    assert.deepEqual(set.in.request.servers, {
      foundry: {
        type: "http",
        url: `${foundry.url}/mcp`,
        headers: { Authorization: "Bearer hxr_turn" },
      },
    });
    const order =
      entries.findIndex((e) => e.in?.request?.subtype === "mcp_set_servers") <
      entries.findIndex((e) => e.in?.type === "user");
    assert.ok(
      order,
      "Foundry's server is registered before the message is sent",
    );
    const { canUseTool } = entries.find((e) => e.canUseTool);
    assert.equal(
      canUseTool.bash.behavior,
      "deny",
      "anything but Foundry's tools is denied",
    );
    assert.equal(canUseTool.foundry.behavior, "allow");
    assert.equal(entries.find((e) => e.mcp).mcp.status, 200);
    assert.equal(
      foundry.calls.find((c) => c.path === "/mcp")?.auth,
      "Bearer hxr_turn",
      "the CLI calls Foundry with the turn's token",
    );

    const texts = foundry.sent(claimPath("text"));
    assert.ok(texts.length >= 2);
    assert.deepEqual(
      texts.at(-1),
      { step: 1, text: "You have Sales graph.", final: true },
      "the step's final text last",
    );
    assert.ok(texts.slice(0, -1).every((t) => !t.final && t.step === 1));
    assert.deepEqual(foundry.sent(claimPath("finish")), [
      { end: "answered", steps: 1, session_id: "sess-new" },
    ]);
  });

  it("resumes the thread's session, and starts afresh told the thread when the CLI lost it", async () => {
    await runTurn(turn({ resume: "sess-old" }), options());
    const resumed = (await logged()).find((e) => e.argv);
    assert.ok(
      resumed.argv.includes("--resume=sess-old") ||
        resumed.argv.includes("--resume"),
      `${resumed.argv}`,
    );
    assert.deepEqual(foundry.sent(claimPath("finish")).at(-1), {
      end: "answered",
      steps: 1,
      session_id: "sess-old",
    });

    foundry.calls = [];
    env.FAKE_CLAUDE_SCENARIO = "lost_session";
    await writeFile(log, "");
    await runTurn(
      turn({ resume: "sess-gone", history: "The person: Hi\n\nYou: Hello." }),
      options(),
    );
    const entries = await logged();
    const starts = entries.filter((e) => e.argv);
    assert.equal(starts.length, 2, "once resumed, once afresh");
    assert.ok(!starts[1].argv.some((a: string) => a.startsWith("--resume")));
    const prompts = entries
      .filter((e) => e.prompt !== undefined)
      .map((e) => e.prompt);
    assert.equal(prompts[0], "Which ontologies do I have?");
    assert.ok(
      prompts[1].startsWith("The person: Hi"),
      "afresh, it is told the thread",
    );
    assert.deepEqual(foundry.sent(claimPath("finish")), [
      { end: "answered", steps: 1, session_id: "sess-new" },
    ]);
  });

  for (const [scenario, end] of [
    ["signed_out", { end: "failed", failure: "signed_out" }],
    ["rate_limited", { end: "failed", failure: "rate_limited" }],
    ["max_turns", { end: "stopped", reason: "max_steps" }],
  ] as const) {
    it(`reports ${scenario} as Foundry words it`, async () => {
      env.FAKE_CLAUDE_SCENARIO = scenario;
      await runTurn(turn(), options());
      const [finished] = foundry.sent(claimPath("finish"));
      assert.deepEqual(
        { ...finished, steps: undefined, session_id: undefined },
        { ...end, steps: undefined, session_id: undefined },
      );
    });
  }

  it("reports a CLI that crashed or isn't there", async () => {
    env.FAKE_CLAUDE_SCENARIO = "crash";
    await runTurn(turn(), options());
    const crashed = foundry.sent(claimPath("finish"))[0];
    assert.equal(crashed.end, "failed");
    assert.equal(crashed.failure, "cli_error");

    foundry.calls = [];
    await runTurn(turn(), options({ claude: join(dir, "no-such-claude") }));
    assert.deepEqual(foundry.sent(claimPath("finish")), [
      { end: "failed", failure: "not_installed", steps: 0 },
    ]);
  });

  it("stops at once when Foundry takes the turn back, and reports nothing", async () => {
    env.FAKE_CLAUDE_SCENARIO = "slow";
    foundry.lost.add(CLAIM);
    const started = Date.now();
    const outcome = await runTurn(turn(), options({ renewMs: 50 }));
    assert.equal(outcome, "stopped: turn_lost");
    assert.ok(Date.now() - started < 10_000);
    assert.deepEqual(foundry.sent(claimPath("finish")), []);
  });

  it("stops at the turn's wall time, and has Foundry end it then", async () => {
    env.FAKE_CLAUDE_SCENARIO = "slow";
    foundry.overtime.add(CLAIM);
    const outcome = await runTurn(
      turn({ deadline: new Date(Date.now() + 300).toISOString() }),
      options(),
    );
    assert.equal(outcome, "stopped: wall_time");
    assert.deepEqual(
      foundry.sent(claimPath("finish")),
      [],
      "Foundry ends a turn at its wall time",
    );
    assert.equal(
      foundry.sent(claimPath("renew")).length,
      1,
      "a last renew past its time tells Foundry, which ends it at once",
    );
  });

  it("says a step's text before the tool call it goes on to, and each step's as its own", async () => {
    env.FAKE_CLAUDE_SCENARIO = "two_steps";
    const outcome = await runTurn(turn(), options());
    assert.equal(outcome, "answered");
    const texts = foundry.sent(claimPath("text"));
    const finals = texts.filter((t) => t.final);
    assert.deepEqual(finals, [
      { step: 1, text: "Let me look.", final: true },
      { step: 2, text: "You have Sales graph.", final: true },
    ]);
    const second = texts.findIndex((t) => t.step === 2);
    assert.ok(second > 0);
    assert.ok(
      texts.slice(0, second).every((t) => t.step === 1),
      "step 2's text is never shown as step 1's",
    );
    const at = (pred: (c: { path: string; body: any }) => boolean) =>
      foundry.calls.findIndex(pred);
    assert.ok(
      at(
        (c) =>
          c.path === claimPath("text") && c.body.final && c.body.step === 1,
      ) < at((c) => c.path === "/mcp"),
      "step 1's text is said before its tool call runs",
    );
    assert.deepEqual(foundry.sent(claimPath("finish")), [
      { end: "answered", steps: 2, session_id: "sess-new" },
    ]);
  });
});

describe("the helper", () => {
  it("claims and runs turns until stopped, and stops when revoked", async () => {
    foundry.queue = [turn()];
    const stop = new AbortController();
    const lines: string[] = [];
    const serving = serve({
      ...options(),
      signal: stop.signal,
      log: (l) => lines.push(l),
    });
    for (
      let i = 0;
      i < 200 && foundry.sent(claimPath("finish")).length === 0;
      i++
    )
      await new Promise((r) => setTimeout(r, 25));
    stop.abort();
    await serving;
    const max = [
      { runtime: "claude_code", state: "signed_in", subscription: "max" },
    ];
    assert.deepEqual(foundry.sent("/agent-host/hello"), [
      { runtimes: ["claude_code"], version: VERSION, accounts: max },
    ]);
    assert.deepEqual(foundry.sent("/agent-host/claim")[0], {
      runtimes: ["claude_code"],
      version: VERSION,
      accounts: max,
    });
    assert.equal(foundry.sent(claimPath("finish")).length, 1);
    assert.ok(lines.some((l) => l.includes("Paired as Ada's Mac")));

    // Revoked, it deletes what Claude Code kept of every thread.
    const ran = await threadDir(
      { workspaceId: "ws-1", threadId: "thread-1" },
      env,
    );
    kept.set(ran, ["sess-new"]);
    foundry.revoked = true;
    const told: string[] = [];
    assert.equal(
      await serve({ ...options(), log: (l) => told.push(l) }),
      "revoked",
    );
    assert.deepEqual(kept.get(ran), []);
    assert.deepEqual(await listThreads(env), []);
    assert.ok(
      told.some((l) => l.includes("revoked") && l.includes("1 thread")),
    );
  });

  it("deletes the sessions of threads Foundry says are gone", async () => {
    const live = { workspaceId: "ws-1", threadId: "thread-live" };
    const gone = { workspaceId: "ws-1", threadId: "thread-gone" };
    for (const t of [live, gone])
      kept.set(await threadDir(t, env), ["s-" + t.threadId]);
    foundry.deleted.add("thread-gone");
    const lines: string[] = [];
    await sweep(new Foundry(foundry.url, "hxh_token"), [sessions], env, (l) =>
      lines.push(l),
    );
    assert.deepEqual(await listThreads(env), [live]);
    assert.deepEqual(foundry.sent("/agent-host/threads/gone"), [
      {
        threads: [
          { workspace_id: "ws-1", thread_id: "thread-gone" },
          { workspace_id: "ws-1", thread_id: "thread-live" },
        ],
      },
    ]);
    assert.equal(lines.length, 0);

    // Foundry unreachable: nothing is deleted, and the next sweep tries again.
    await sweep(
      new Foundry("http://127.0.0.1:1", "hxh_token"),
      [sessions],
      env,
      (l) => lines.push(l),
    );
    assert.deepEqual(await listThreads(env), [live]);
    assert.ok(lines.some((l) => l.includes("trying again later")));
    // Revoked: the sweep says so, for serve to forget every thread.
    foundry.revoked = true;
    await assert.rejects(
      sweep(new Foundry(foundry.url, "hxh_token"), [sessions], env, () => {}),
      (e: unknown) => e instanceof FoundryError && e.code === "unauthenticated",
    );
  });

  it("goes on past a thread one CLI can't delete, at a sweep and when revoked", async () => {
    const bad = { workspaceId: "ws-1", threadId: "thread-bad" };
    const good = { workspaceId: "ws-1", threadId: "thread-good" };
    const badDir = await threadDir(bad, env);
    kept.set(await threadDir(good, env), ["s-good"]);
    // One CLI's list fails for one thread (its app-server didn't start).
    const flaky: Sessions = {
      list: (d) =>
        d === badDir
          ? Promise.reject(new Error("Codex exited (1)"))
          : sessions.list(d),
      delete: (id, d) => sessions.delete(id, d),
    };
    foundry.deleted.add("thread-bad");
    foundry.deleted.add("thread-good");
    const lines: string[] = [];
    await sweep(new Foundry(foundry.url, "hxh_token"), [flaky], env, (l) =>
      lines.push(l),
    );
    assert.deepEqual(await listThreads(env), [bad], "the good one went");
    assert.deepEqual(
      kept.get(join(dir, "state", "threads", "ws-1", "thread-good")),
      [],
    );
    assert.ok(
      lines.some(
        (l) => l.includes("thread-bad") && l.includes("trying again later"),
      ),
    );

    kept.set(await threadDir(good, env), ["s-good"]);
    foundry.revoked = true;
    const told: string[] = [];
    const cli = {
      ...claudeCli(FAKE_CLAUDE, env, { sessions }),
      sessions: flaky,
    };
    assert.equal(
      await serve({ ...options(), clis: [cli], log: (l) => told.push(l) }),
      "revoked",
      "the revoke is how it ends, not the CLI's failure",
    );
    assert.deepEqual(await listThreads(env), [bad]);
    assert.ok(
      told.some(
        (l) =>
          l.includes("revoked") &&
          l.includes("of 1 thread;") &&
          l.includes("1 couldn't be deleted"),
      ),
      told.join("\n"),
    );
  });

  it("asks after at most a hundred threads a call", async () => {
    for (let i = 0; i < 150; i++)
      await threadDir(
        { workspaceId: "ws-1", threadId: `t-${String(i).padStart(3, "0")}` },
        env,
      );
    foundry.deleted.add("t-149");
    await sweep(
      new Foundry(foundry.url, "hxh_token"),
      [sessions],
      env,
      () => {},
    );
    assert.deepEqual(
      foundry.sent("/agent-host/threads/gone").map((b) => b.threads.length),
      [100, 50],
    );
    assert.equal((await listThreads(env)).length, 149);
  });

  it("prints its own commands as the person runs them, through npx", () => {
    assert.equal(
      invoke("run"),
      `npx -y @helixdb/foundry-agent-host@${VERSION} run`,
    );
  });

  it("says what Claude Code is signed in to, and that a turn found it signed out", async () => {
    env.FAKE_CLAUDE_SCENARIO = "signed_out";
    foundry.queue = [turn()];
    const stop = new AbortController();
    const serving = serve({ ...options(), signal: stop.signal });
    const after = () => {
      const i = foundry.calls.findIndex((c) => c.path === claimPath("finish"));
      return i < 0
        ? []
        : foundry.calls
            .slice(i + 1)
            .filter((c) => c.path === "/agent-host/claim");
    };
    for (let i = 0; i < 200 && !after().length; i++)
      await new Promise((r) => setTimeout(r, 25));
    stop.abort();
    await serving;
    assert.equal(
      foundry.sent("/agent-host/claim")[0].accounts[0].state,
      "signed_in",
      "it starts signed in",
    );
    assert.deepEqual(after()[0]?.body.accounts, [
      { runtime: "claude_code", state: "signed_out" },
    ]);
  });

  it("says Claude Code is signed out, and asks it again on a schedule", async () => {
    env.FAKE_CLAUDE_SCENARIO = "no_account";
    const stop = new AbortController();
    const lines: string[] = [];
    const serving = serve({
      ...options(),
      signal: stop.signal,
      checkMs: 50,
      log: (l) => lines.push(l),
    });
    for (
      let i = 0;
      i < 200 && foundry.sent("/agent-host/claim").length === 0;
      i++
    )
      await new Promise((r) => setTimeout(r, 25));
    assert.deepEqual(foundry.sent("/agent-host/hello")[0].accounts, [
      { runtime: "claude_code", state: "signed_out" },
    ]);
    assert.ok(lines.some((l) => l.includes("isn't signed in")));
    // The person signs in: the next check says so.
    env.FAKE_CLAUDE_SCENARIO = "answer";
    const signedIn = () =>
      foundry
        .sent("/agent-host/claim")
        .some((b) => b.accounts[0]?.subscription === "max");
    for (let i = 0; i < 200 && !signedIn(); i++)
      await new Promise((r) => setTimeout(r, 25));
    stop.abort();
    await serving;
    assert.ok(signedIn());
  });

  it("tells a subscription from another sign-in, or none", () => {
    assert.deepEqual(
      claudeAccount({ subscriptionType: "pro", email: "ada@example.com" }),
      { runtime: "claude_code", state: "signed_in", subscription: "pro" },
    );
    assert.deepEqual(
      claudeAccount({ subscriptionType: "x\n".repeat(40) }).state,
      "signed_in",
    );
    assert.equal(
      (
        claudeAccount({ subscriptionType: "x\n".repeat(40) }) as {
          subscription: string;
        }
      ).subscription,
      "x".repeat(32),
      "printable, at most 32 bytes",
    );
    assert.deepEqual(claudeAccount({ email: "ada@example.com" }), {
      runtime: "claude_code",
      state: "signed_in",
    });
    assert.deepEqual(claudeAccount({ tokenSource: "none" }), {
      runtime: "claude_code",
      state: "signed_out",
    });
    assert.deepEqual(claudeAccount({}), {
      runtime: "claude_code",
      state: "signed_out",
    });
    assert.deepEqual(
      claudeAccount({
        subscriptionType: "max",
        apiKeySource: "ANTHROPIC_API_KEY",
      }),
      { runtime: "claude_code", state: "signed_in" },
      "a key outranks the plan: its turns bill the key's account",
    );
    assert.deepEqual(
      claudeAccount({ subscriptionType: "max", apiKeySource: "none" }),
      { runtime: "claude_code", state: "signed_in", subscription: "max" },
    );
  });

  it("runs on the model and effort its person picked, else on the CLI's own", async () => {
    const flags = async (over: Parameters<typeof turn>[0]) => {
      await writeFile(log, "");
      assert.equal(await runTurn(turn(over), options()), "answered");
      const { argv } = (await logged()).find((e) => e.argv);
      return (argv as string[])
        .filter(
          (a) =>
            a.startsWith("--model") ||
            a.startsWith("--effort") ||
            a.startsWith("--thinking"),
        )
        .sort();
    };
    assert.deepEqual(
      await flags({ model: "claude-sonnet-5", effort: "high" }),
      ["--effort=high", "--model=claude-sonnet-5"],
      "the pick, and thinking left to the CLI's default for the model",
    );
    assert.deepEqual(await flags({}), [], "no pick: the CLI's own model");
    assert.deepEqual(
      await flags({ model: CLAUDE_DEFAULT, effort: "low" }),
      ["--effort=low"],
      "its default row is its own model: started without --model",
    );
  });

  it("lists the models Claude Code starts with, as Foundry keeps them", async () => {
    env.FAKE_CLAUDE_MODELS = JSON.stringify([
      {
        value: "default",
        displayName: "Default (recommended)",
        description: "Opus 5.5",
        supportsEffort: true,
        supportedEffortLevels: ["low", "medium", "high", "xhigh", "max"],
      },
      {
        value: "claude-sonnet-5",
        displayName: "Sonnet 5",
        description: "",
        supportsEffort: true,
        supportedEffortLevels: ["high", "low"],
      },
      { value: "haiku", displayName: "Haiku", description: "" },
      {
        value: "claude-zdr-only",
        displayName: "Not here",
        description: "",
        disabled: true,
      },
    ]);
    assert.deepEqual(await checkAccount(FAKE_CLAUDE, env), {
      runtime: "claude_code",
      state: "signed_in",
      subscription: "max",
      models: [
        {
          id: "default",
          label: "Default (recommended)",
          efforts: ["low", "medium", "high"],
          default: true,
        },
        {
          id: "claude-sonnet-5",
          label: "Sonnet 5",
          efforts: ["low", "high"],
        },
        { id: "haiku", label: "Haiku", efforts: [] },
      ],
    });
    env.FAKE_CLAUDE_SCENARIO = "no_account";
    assert.deepEqual(
      await checkAccount(FAKE_CLAUDE, env),
      { runtime: "claude_code", state: "signed_out" },
      "a CLI signed out offers no model",
    );
  });

  it("reads Claude Code's model rows without trust", () => {
    assert.deepEqual(
      claudeModels([
        // supportsEffort off: its levels aren't offered.
        {
          value: "a",
          displayName: "A",
          description: "",
          supportsEffort: false,
          supportedEffortLevels: ["low"],
        },
        { value: 7, displayName: "B", description: "" } as any,
        null as any,
        { value: "c", displayName: 9, description: "" } as any,
      ]),
      [
        { id: "a", label: "A", efforts: [] },
        { id: "c", label: "c", efforts: [] },
      ],
    );
    assert.deepEqual(claudeModels([]), []);
    assert.deepEqual(
      claudeAccount({ email: "ada@example.com" }, [
        { value: "opus", displayName: "Opus", description: "" },
      ]),
      {
        runtime: "claude_code",
        state: "signed_in",
        models: [{ id: "opus", label: "Opus", efforts: [] }],
      },
    );
    assert.deepEqual(
      claudeAccount({}, [
        { value: "opus", displayName: "Opus", description: "" },
      ]),
      { runtime: "claude_code", state: "signed_out" },
    );
  });

  it("keeps a CLI's models as Foundry keeps them", () => {
    assert.deepEqual(
      offered([
        {
          id: "opus",
          label: "Opus\u0007 5",
          efforts: ["high", "low", "max" as any, "low"],
          default: true,
        },
        { id: "opus", label: "again", efforts: [] },
        { id: "", label: "no id", efforts: [] },
        { id: " padded", label: "", efforts: [] },
        { id: "bidi\u202e", label: "", efforts: [] },
        { id: "x".repeat(129), label: "", efforts: [] },
        { id: "sonnet", label: "", efforts: [], default: true },
        { id: "y".repeat(128), label: "z".repeat(80), efforts: [] },
      ]),
      [
        {
          id: "opus",
          label: "Opus 5",
          efforts: ["low", "high"],
          default: true,
        },
        { id: "sonnet", label: "sonnet", efforts: [] },
        { id: "y".repeat(128), label: "z".repeat(64), efforts: [] },
      ],
      "each id once, printable and bounded, Foundry's efforts low to high, one default",
    );
    const many = Array.from({ length: MAX_MODELS + 5 }, (_, i) => ({
      id: `m${i}`,
      label: "",
      efforts: [],
    }));
    assert.equal(offered(many).length, MAX_MODELS);
  });

  it("passes the person's environment on as it is, with their other MCP sources and IDE off", () => {
    const e = cliEnv({
      ANTHROPIC_API_KEY: "sk-ant-…",
      ANTHROPIC_AUTH_TOKEN: "tok",
      HOME: "/home/ada",
      UNSET: undefined,
    });
    assert.equal(e.ANTHROPIC_API_KEY, "sk-ant-…");
    assert.equal(e.ANTHROPIC_AUTH_TOKEN, "tok");
    assert.equal(e.HOME, "/home/ada");
    assert.ok(!("UNSET" in e));
    assert.equal(e.ENABLE_CLAUDEAI_MCP_SERVERS, "false");
  });

  it("says a CLI signed in with a key isn't on a subscription", async () => {
    env.ANTHROPIC_API_KEY = "sk-ant-theirs";
    assert.deepEqual(await checkAccount(FAKE_CLAUDE, env), {
      runtime: "claude_code",
      state: "signed_in",
    });
  });

  it("words a CLI's failures", () => {
    assert.deepEqual(failureOf("Invalid API key · Please run /login"), {
      end: "failed",
      failure: "signed_out",
    });
    assert.deepEqual(failureOf("OAuth token has expired"), {
      end: "failed",
      failure: "signed_out",
    });
    assert.deepEqual(failureOf("Claude AI usage limit reached|1900000000"), {
      end: "failed",
      failure: "rate_limited",
    });
    assert.deepEqual(
      failureOf("Credit balance is too low"),
      {
        end: "failed",
        failure: "cli_error",
        detail: "Credit balance is too low",
      },
      "an API account out of credit is no sign-out: /login wouldn't help",
    );
    assert.deepEqual(failureOf("boom"), {
      end: "failed",
      failure: "cli_error",
      detail: "boom",
    });
    assert.equal(
      promptText(turn({ history: "earlier" }), false),
      "earlier\n\n---\n\nWhich ontologies do I have?",
    );
    assert.equal(
      promptText(turn({ history: "earlier" }), true),
      "Which ontologies do I have?",
    );
  });

  it("finds the person's claude and codex", async () => {
    assert.equal(await findCli("claude", FAKE_CLAUDE, env), FAKE_CLAUDE);
    assert.equal(await findCli("claude", join(dir, "nope"), env), undefined);
    assert.equal(
      await findCli("claude", undefined, {
        ...env,
        FOUNDRY_CLAUDE_PATH: FAKE_CLAUDE,
      }),
      FAKE_CLAUDE,
    );
    assert.equal(
      await findCli("claude", undefined, { PATH: dir, HOME: dir }),
      undefined,
    );
    assert.equal(
      await findCli("codex", undefined, {
        ...env,
        FOUNDRY_CODEX_PATH: FAKE_CODEX,
      }),
      FAKE_CODEX,
    );
    assert.equal(
      await findCli("codex", undefined, { PATH: dir, HOME: dir }),
      undefined,
    );
  });

  it("is the version its package says", async () => {
    const pkg = JSON.parse(
      await readFile(new URL("../package.json", import.meta.url), "utf8"),
    );
    assert.equal(VERSION, pkg.version);
  });
});

describe("starting and stopping", () => {
  const CLI = fileURLToPath(new URL("../src/cli.ts", import.meta.url));
  /** Runs the helper's command line as the person does: its exit code and what it printed. */
  const cli = (args: string[], over: NodeJS.ProcessEnv = {}) =>
    new Promise<{ code: number | null; out: string }>((resolve) => {
      execFile(
        process.execPath,
        [CLI, ...args],
        { env: { ...env, ...over }, timeout: 30_000 },
        (e, stdout, stderr) =>
          resolve({
            code: e ? ((e as { code?: number }).code ?? null) : 0,
            out: stdout + stderr,
          }),
      );
    });
  const pair = () =>
    savePaired(
      {
        foundry: foundry.url,
        hostId: "host-1",
        name: "Ada's Mac",
        token: "hxh_token",
      },
      configPath(env),
    );

  it("waits for a Foundry restarting, then says hello and runs", async () => {
    foundry.helloRefusals = [
      [503, "internal"],
      [502, "internal"],
    ];
    const stop = new AbortController();
    const lines: string[] = [];
    const serving = serve({
      ...options(),
      helloRetryMs: 5,
      signal: stop.signal,
      log: (l) => lines.push(l),
    });
    for (
      let i = 0;
      i < 200 && foundry.sent("/agent-host/claim").length === 0;
      i++
    )
      await new Promise((r) => setTimeout(r, 25));
    stop.abort();
    assert.equal(await serving, "stopped");
    assert.equal(foundry.sent("/agent-host/hello").length, 3);
    assert.equal(
      lines.filter((l) => l.includes("trying again in")).length,
      2,
      lines.join("\n"),
    );
    assert.ok(lines.some((l) => l.includes("Paired as Ada's Mac")));
  });

  it("waits for a Foundry not running yet, backing off, until stopped", async () => {
    const stop = new AbortController();
    const lines: string[] = [];
    const serving = serve({
      ...options(),
      // Nothing listens there.
      foundry: new Foundry("http://127.0.0.1:9", "hxh_token"),
      helloRetryMs: 1_000,
      signal: stop.signal,
      log: (l) => lines.push(l),
    });
    for (let i = 0; i < 400 && lines.length < 3; i++)
      await new Promise((r) => setTimeout(r, 25));
    stop.abort();
    assert.equal(await serving, "stopped", "stopped while it waits");
    assert.ok(lines.every((l) => l.includes("isn't reachable")));
    // Each wait doubles the last.
    assert.deepEqual(
      lines.slice(0, 3).map((l) => /trying again in (\d+) s\.$/.exec(l)?.[1]),
      ["1", "2", "4"],
    );
  });

  it("throws a hello Foundry refused for good", async () => {
    foundry.helloRefusals = [[400, "invalid_arguments"]];
    await assert.rejects(
      serve({ ...options(), helloRetryMs: 5 }),
      (e: unknown) =>
        e instanceof FoundryError && e.code === "invalid_arguments",
    );
    assert.equal(foundry.sent("/agent-host/hello").length, 1);
  });

  it("ends cleanly, saying to pair again, once Foundry no longer knows it", async () => {
    await pair();
    foundry.revoked = true;
    const { code, out } = await cli(["run", "--claude", FAKE_CLAUDE]);
    assert.equal(code, 0, out);
    assert.match(out, /revoked, or the install's data was reset/);
    assert.match(out, /run the pair command it shows/);
  });

  it("fails, so its service starts it again, on anything else", async () => {
    await pair();
    foundry.helloRefusals = [[400, "invalid_arguments"]];
    const { code } = await cli(["run", "--claude", FAKE_CLAUDE]);
    assert.equal(code, 1);
    const unpaired = await cli(["run", "--claude", FAKE_CLAUDE], {
      FOUNDRY_AGENT_HOST_CONFIG: join(dir, "nowhere.json"),
    });
    assert.equal(unpaired.code, 1);
    assert.match(unpaired.out, /Not paired/);
  });

  it("says when a key in its environment bills an API account, and passes it on", async () => {
    await pair();
    foundry.revoked = true;
    const { out } = await cli(["run", "--claude", FAKE_CLAUDE], {
      ANTHROPIC_API_KEY: "sk-ant-theirs",
    });
    assert.match(
      out,
      /ANTHROPIC_API_KEY is set here, so Claude Code signs in with it ahead of your Claude subscription/,
    );
    assert.doesNotMatch(out, /sk-ant-theirs/);
    assert.equal(
      keyWarning({ ANTHROPIC_API_KEY: "", ANTHROPIC_AUTH_TOKEN: undefined }),
      undefined,
    );
    assert.match(
      keyWarning({ ANTHROPIC_API_KEY: "a", ANTHROPIC_AUTH_TOKEN: "b" })!,
      /^ANTHROPIC_API_KEY and ANTHROPIC_AUTH_TOKEN are set here, .* \(env -u ANTHROPIC_API_KEY -u ANTHROPIC_AUTH_TOKEN …\), or use install, whose service doesn't have them\.$/,
    );
    // Which sign-in Claude Code uses stays the person's: the key goes on.
    assert.equal(
      cliEnv({ ANTHROPIC_API_KEY: "sk-ant-theirs" }).ANTHROPIC_API_KEY,
      "sk-ant-theirs",
    );
  });
});

describe("install", () => {
  const s = {
    npx: "/usr/local/bin/npx",
    claude: "/Users/ada/.local/bin/claude",
    path: "/usr/local/bin:/usr/bin:/bin",
    home: "/Users/ada",
  };
  it("keeps the pinned helper running with the person's claude", async () => {
    assert.deepEqual(command(s), [
      "/usr/local/bin/npx",
      "-y",
      `@helixdb/foundry-agent-host@${VERSION}`,
      "run",
      "--claude",
      "/Users/ada/.local/bin/claude",
    ]);
    const plist = launchdPlist({ ...s, claude: "/Users/a&b/claude" });
    assert.match(plist, /<string>\/Users\/a&amp;b\/claude<\/string>/);
    // Started again after a failure, never after a clean end (revoked).
    assert.match(
      plist,
      /<key>KeepAlive<\/key>\s*<dict>\s*<key>SuccessfulExit<\/key>\s*<false\/>\s*<\/dict>/,
    );
    const unit = systemdUnit(s);
    assert.ok(
      unit
        .split("\n")
        .includes(
          `ExecStart="/usr/local/bin/npx" "-y" "@helixdb/foundry-agent-host@${VERSION}" "run" "--claude" "/Users/ada/.local/bin/claude"`,
        ),
      unit,
    );
    assert.match(unit, /^Restart=on-failure$/m);
    assert.match(
      unit,
      /^Environment="PATH=\/usr\/local\/bin:\/usr\/bin:\/bin"$/m,
    );
    // With Codex too: both named, and the person's CODEX_HOME kept.
    const both = {
      ...s,
      codex: "/Users/ada/.npm-global/bin/codex",
      codexHome: "/Users/ada/.codex-work",
    };
    assert.deepEqual(command(both).slice(4), [
      "--claude",
      "/Users/ada/.local/bin/claude",
      "--codex",
      "/Users/ada/.npm-global/bin/codex",
    ]);
    assert.match(
      systemdUnit(both),
      /^Environment="CODEX_HOME=\/Users\/ada\/\.codex-work"$/m,
    );
    assert.match(
      launchdPlist(both),
      /<key>CODEX_HOME<\/key>\s*<string>\/Users\/ada\/\.codex-work<\/string>/,
    );
    const codexOnly = { ...both, claude: undefined };
    assert.deepEqual(command(codexOnly).slice(4), [
      "--codex",
      "/Users/ada/.npm-global/bin/codex",
    ]);
    assert.deepEqual(plan("darwin", s, 501).commands, [
      ["launchctl", "bootout", "gui/501/com.helix-db.foundry-agent-host"],
      [
        "launchctl",
        "bootstrap",
        "gui/501",
        "/Users/ada/Library/LaunchAgents/com.helix-db.foundry-agent-host.plist",
      ],
    ]);
    assert.equal(
      plan("linux", s, 1000).file,
      "/Users/ada/.config/systemd/user/foundry-agent-host.service",
    );
    assert.throws(() => plan("win32", s, 0), /run it yourself/);
  });

  it("checks the unit's command runs, then writes the unit and starts it, a bootout of nothing being no error", async () => {
    const ran: string[][] = [];
    const done = await install(
      { ...s, home: dir },
      {
        platform: "darwin",
        uid: 501,
        exec: async (cmd, args) => {
          ran.push([cmd, ...args]);
          if (args[0] === "bootout") throw new Error("not loaded");
          return { stdout: args.includes("--version") ? `${VERSION}\n` : "" };
        },
      },
    );
    assert.equal(await readFile(done.file, "utf8"), done.body);
    assert.deepEqual(ran, [
      [
        "/usr/local/bin/npx",
        "-y",
        `@helixdb/foundry-agent-host@${VERSION}`,
        "--version",
      ],
      ["launchctl", "bootout", "gui/501/com.helix-db.foundry-agent-host"],
      ["launchctl", "bootstrap", "gui/501", done.file],
    ]);
    await assert.rejects(
      install(
        { ...s, home: dir },
        {
          platform: "linux",
          uid: 1000,
          exec: async (cmd) => {
            if (cmd === "systemctl") throw new Error("no systemd");
            return { stdout: VERSION };
          },
        },
      ),
      /no systemd/,
    );
    const dry = await install(
      { ...s, home: join(dir, "dry") },
      {
        platform: "linux",
        dryRun: true,
        exec: async () => assert.fail("a dry run runs nothing"),
      },
    );
    await assert.rejects(readdir(join(dir, "dry")), "a dry run writes nothing");
    assert.match(dry.body, /ExecStart=/);
  });

  it("writes no unit npx can't run", async () => {
    for (const [exec, why] of [
      [
        async () => {
          throw new Error("npm error 404 Not Found");
        },
        /npm error 404 Not Found/,
      ],
      [async () => ({ stdout: "0.0.1\n" }), /\(0\.0\.1\)/],
      [async () => ({ stdout: "" }), /\(it said nothing\)/],
    ] as const) {
      const ran: string[] = [];
      await assert.rejects(
        install(
          { ...s, home: join(dir, "bad") },
          {
            platform: "darwin",
            uid: 501,
            exec: async (cmd) => {
              ran.push(cmd);
              return exec();
            },
          },
        ),
        (e: Error) =>
          why.test(e.message) &&
          e.message.includes("so the service would never start") &&
          e.message.includes(
            `npm view @helixdb/foundry-agent-host@${VERSION} version`,
          ),
      );
      assert.deepEqual(ran, ["/usr/local/bin/npx"], "nothing started");
      await assert.rejects(readdir(join(dir, "bad")), "nothing written");
    }
  });
});

describe("doctor", () => {
  it("says what stands in the way", async () => {
    let checks = await doctor({ claude: FAKE_CLAUDE, env });
    assert.ok(
      checks.some((c) => !c.ok && c.what.startsWith("Paired with Foundry")),
    );
    await savePaired(
      {
        foundry: foundry.url,
        hostId: "host-1",
        name: "Ada's Mac",
        token: "hxh_token",
      },
      configPath(env),
    );
    checks = await doctor({ claude: FAKE_CLAUDE, env });
    assert.deepEqual(
      checks.filter((c) => !c.ok),
      [],
      JSON.stringify(checks),
    );
    assert.ok(
      checks.some((c) => c.what.includes("knows this computer as Ada's Mac")),
    );
    assert.ok(
      checks.some(
        (c) =>
          c.what === "Claude Code 9.9.9 (Claude Code) (" + FAKE_CLAUDE + ")",
      ),
    );
    assert.deepEqual(foundry.sent("/agent-host/hello").at(-1)?.accounts, [
      { runtime: "claude_code", state: "signed_in", subscription: "max" },
    ]);
    assert.ok(
      checks.some((c) =>
        c.what.startsWith(
          "Signed in to a Claude max subscription as ada@example.com",
        ),
      ),
    );

    // A key in its environment bills an API account, not the plan.
    checks = await doctor({
      claude: FAKE_CLAUDE,
      env: { ...env, ANTHROPIC_AUTH_TOKEN: "tok" },
    });
    assert.deepEqual(
      checks.find(
        (c) =>
          c.what ===
          "No API key in this environment outranks your Claude subscription",
      ),
      {
        ok: false,
        what: "No API key in this environment outranks your Claude subscription",
        fix: keyWarning({ ANTHROPIC_AUTH_TOKEN: "tok" }),
      },
    );

    env.FAKE_CLAUDE_SCENARIO = "no_account";
    foundry.revoked = true;
    checks = await doctor({ claude: FAKE_CLAUDE, env });
    assert.deepEqual(
      checks.filter((c) => !c.ok).map((c) => c.what),
      [`Foundry at ${foundry.url}`, "Signed in to a Claude subscription"],
    );
    checks = await doctor({ claude: join(dir, "none"), env });
    assert.equal(checks.at(-1)?.what, "Claude Code installed");
  });
});
