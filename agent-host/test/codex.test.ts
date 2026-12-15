// The helper on Codex, against test/fake-codex.mjs (a stand-in for its
// app-server) and a fake Foundry: what it starts Codex with, what it
// answers Codex's requests, and how it reports a turn. The isolation itself
// is checked against the real Codex in real-codex.test.ts.

import assert from "node:assert/strict";
import { mkdtemp, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, before, beforeEach, describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import {
  CODEX_SERVER,
  MIN_CODEX,
  TOKEN_ENV,
  answer,
  atLeast,
  checkCodex,
  codexAccount,
  codexCli,
  codexConfig,
  codexDefaults,
  codexFailure,
  codexModels,
  codexPick,
  codexSessions,
  LOCKED,
  unheld,
  unheldDetail,
} from "../src/codex.ts";
import {
  configPath,
  forgetThread,
  savePaired,
  threadDir,
} from "../src/config.ts";
import { doctor } from "../src/doctor.ts";
import { Foundry } from "../src/foundry.ts";
import { service } from "../src/install.ts";
import { runTurn, serve, type RunOptions } from "../src/run.ts";
import { VERSION } from "../src/version.ts";
import { FakeFoundry, claimPath, turn } from "./fake-foundry.ts";

const FAKE_CODEX = fileURLToPath(new URL("./fake-codex.mjs", import.meta.url));

let foundry: FakeFoundry;
let dir: string;
let env: NodeJS.ProcessEnv;
let log: string;

before(async () => {
  foundry = await new FakeFoundry().start();
});
after(() => foundry.stop());
beforeEach(async () => {
  foundry.calls = [];
  foundry.queue = [];
  foundry.lost.clear();
  foundry.revoked = false;
  dir = await mkdtemp(join(tmpdir(), "agent-host-codex-"));
  log = join(dir, "codex.log");
  env = {
    PATH: process.env.PATH,
    HOME: dir,
    FOUNDRY_AGENT_HOST_CONFIG: join(dir, "config", "agent-host.json"),
    FOUNDRY_AGENT_HOST_STATE: join(dir, "state"),
    FAKE_CODEX_LOG: log,
    FAKE_CODEX_THREADS: join(dir, "codex-threads.json"),
    FAKE_CODEX_SCENARIO: "answer",
    // A key in the person's shell never reaches Codex: it would bill an API account.
    OPENAI_API_KEY: "sk-should-not-pass",
    // Neither CLI is found unless a test names one: not even the pinned Codex
    // on pnpm's PATH.
    FOUNDRY_CLAUDE_PATH: join(dir, "no-claude"),
    FOUNDRY_CODEX_PATH: join(dir, "no-codex"),
  };
});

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

function options(
  over: Partial<RunOptions> & { codex?: string } = {},
): RunOptions {
  const { codex = FAKE_CODEX, ...rest } = over;
  return {
    foundry: new Foundry(foundry.url, "hxh_token"),
    clis: [codexCli(codex, env)],
    version: VERSION,
    concurrency: 1,
    env,
    deltaMs: 10,
    ...rest,
  };
}

/** Models as Codex's model/list lists them: the default, one with fewer efforts, and a hidden one. */
const MODELS = [
  {
    id: "gpt-6",
    model: "gpt-6",
    displayName: "GPT-6",
    hidden: false,
    supportedReasoningEfforts: [
      { reasoningEffort: "low", description: "" },
      { reasoningEffort: "medium", description: "" },
      { reasoningEffort: "high", description: "" },
      { reasoningEffort: "xhigh", description: "" },
    ],
    defaultReasoningEffort: "medium",
    isDefault: true,
  },
  {
    id: "gpt-6-mini",
    model: "gpt-6-mini",
    displayName: "GPT-6 mini",
    hidden: false,
    supportedReasoningEfforts: [
      { reasoningEffort: "minimal", description: "" },
      { reasoningEffort: "low", description: "" },
    ],
    defaultReasoningEffort: "minimal",
    isDefault: false,
  },
  {
    id: "gpt-5-codex",
    model: "gpt-5-codex",
    displayName: "Old",
    hidden: true,
    supportedReasoningEfforts: [],
    defaultReasoningEffort: "low",
    isDefault: false,
  },
];

const codexTurn = (over: Parameters<typeof turn>[0] = {}) =>
  turn({ runtime: "codex", ...over });

describe("a turn on Codex", () => {
  it("runs on the person's Codex with Foundry's tools, and declines every command, change and other tool", async () => {
    const outcome = await runTurn(codexTurn(), options());
    assert.equal(outcome, "answered");
    const entries = await logged();
    const start = entries.find((e) => e.argv && e.argv[0] === "app-server");
    assert.deepEqual(
      start.argv,
      [
        "app-server",
        ...codexConfig(`${foundry.url}/mcp`).flatMap((c) => ["-c", c]),
      ],
      "its shell and other built-in tools off, and Foundry's MCP server",
    );
    assert.ok(
      !start.argv.some((a: string) => a.includes("hxr_")),
      "the turn's token is never in Codex's argv",
    );
    assert.equal(
      start.env.token,
      "hxr_turn",
      "it reaches Codex by environment",
    );
    assert.equal(start.env.OPENAI_API_KEY, null);
    assert.equal(start.cwd, join(dir, "state", "threads", "ws-1", "thread-1"));
    assert.deepEqual(start.cwdEntries, [], "it runs in an empty directory");

    const received = entries.filter((e) => e.received).map((e) => e.received);
    assert.ok(
      received.indexOf("config/read") >= 0 &&
        received.indexOf("config/read") < received.indexOf("thread/start"),
      "what Codex will run with is read back before any thread starts",
    );
    assert.deepEqual(entries.find((e) => e.received === "config/read").params, {
      cwd: start.cwd,
      includeLayers: false,
    });
    const thread = entries.find((e) => e.received === "thread/start");
    assert.deepEqual(thread.params, {
      cwd: start.cwd,
      approvalPolicy: "untrusted",
      sandbox: "read-only",
      approvalsReviewer: "user",
      baseInstructions: "You are the Assistant in Helix Foundry.",
    });
    const asked = Object.fromEntries(
      entries
        .filter((e) => e.asked)
        .map((e) => [
          e.asked === "mcpServer/elicitation/request"
            ? `elicitation:${e.answer.action === "accept" ? CODEX_SERVER : "personal"}`
            : e.asked,
          e.answer,
        ]),
    );
    assert.deepEqual(asked["item/commandExecution/requestApproval"], {
      decision: "decline",
    });
    assert.deepEqual(asked["item/fileChange/requestApproval"], {
      decision: "decline",
    });
    assert.deepEqual(asked["item/permissions/requestApproval"], {
      permissions: {},
      scope: "turn",
    });
    assert.equal(
      asked["elicitation:personal"].action,
      "decline",
      "another server's tool call is declined",
    );
    assert.equal(
      asked[`elicitation:${CODEX_SERVER}`].action,
      "accept",
      "Foundry's runs unasked",
    );
    assert.equal(
      asked["item/tool/requestUserInput"].code,
      -32601,
      "no question goes to the person",
    );

    assert.equal(
      foundry.calls.find((c) => c.path === "/mcp")?.auth,
      "Bearer hxr_turn",
      "Codex calls Foundry with the turn's token",
    );
    const texts = foundry.sent(claimPath("text"));
    assert.deepEqual(
      texts.filter((t) => t.final),
      [
        { step: 1, text: "Let me look.", final: true },
        { step: 2, text: "You have one ontology: Sales graph.", final: true },
      ],
    );
    assert.ok(
      texts.every((t) => !t.text.includes("SUBAGENT")),
      "a sub-agent's text isn't the turn's",
    );
    const [finished] = foundry.sent(claimPath("finish"));
    assert.equal(finished.end, "answered");
    assert.equal(finished.steps, 2);
    assert.match(finished.session_id, /^codex-thread-/);
  });

  it("starts the turn on the model and effort its person picked, and a resumed thread on Codex's defaults for what it didn't pick", async () => {
    env.FAKE_CODEX_MODELS = JSON.stringify(MODELS);
    const started = async (over: Parameters<typeof turn>[0]) => {
      await writeFile(log, "");
      assert.equal(await runTurn(codexTurn(over), options()), "answered");
      const entries = await logged();
      const { params } = entries.find((e) => e.received === "turn/start");
      return {
        model: params.model,
        effort: params.effort,
        listed: entries.some((e) => e.received === "model/list"),
      };
    };
    assert.deepEqual(await started({ model: "gpt-6-mini", effort: "low" }), {
      model: "gpt-6-mini",
      effort: "low",
      listed: false,
    });
    assert.deepEqual(
      await started({}),
      { model: undefined, effort: undefined, listed: false },
      "a fresh thread runs on Codex's defaults unasked",
    );
    assert.deepEqual(
      await started({ model: "gpt-6-mini" }),
      { model: "gpt-6-mini", effort: undefined, listed: false },
      "no effort configured: Codex runs the model at its own, unasked",
    );
    assert.deepEqual(
      await started({ resume: "codex-thread-old" }),
      { model: "gpt-6", effort: "medium", listed: true },
      "a resumed thread keeps its last turn's pick unless told: the default model at its default effort",
    );
    assert.deepEqual(
      await started({ resume: "codex-thread-old", model: "gpt-6-mini" }),
      { model: "gpt-6-mini", effort: "minimal", listed: true },
      "the model picked, at its own default effort",
    );
    assert.deepEqual(
      await started({
        resume: "codex-thread-old",
        model: "gpt-6",
        effort: "high",
      }),
      { model: "gpt-6", effort: "high", listed: false },
    );
    // The person's config.toml names another model and effort: a fresh
    // thread runs them, so a resumed one goes back to them, not to
    // model/list's default.
    env.FAKE_CODEX_CONFIG = JSON.stringify({
      model: "gpt-6-mini",
      model_reasoning_effort: "low",
    });
    assert.deepEqual(
      await started({ resume: "codex-thread-old" }),
      { model: "gpt-6-mini", effort: "low", listed: true },
      "the configuration's model at its effort",
    );
    assert.deepEqual(
      await started({ resume: "codex-thread-old", model: "gpt-6-mini" }),
      { model: "gpt-6-mini", effort: "low", listed: true },
      "the configuration's model picked: at its effort",
    );
    assert.deepEqual(
      await started({ resume: "codex-thread-old", model: "gpt-6" }),
      { model: "gpt-6", effort: "medium", listed: true },
      "another model: at its own default effort",
    );
    assert.deepEqual(
      await started({}),
      { model: undefined, effort: undefined, listed: false },
      "a fresh thread still runs on them unasked",
    );
    assert.deepEqual(
      await started({ model: "gpt-6" }),
      { model: "gpt-6", effort: "medium", listed: true },
      "a fresh thread given another model: at its own default effort, not the configuration's",
    );
    assert.deepEqual(
      await started({ model: "gpt-6-mini" }),
      { model: "gpt-6-mini", effort: undefined, listed: false },
      "the configuration's model: its effort, unasked",
    );
  });

  it("resumes the thread's Codex thread, and starts afresh told the thread when Codex lost it", async () => {
    await runTurn(codexTurn({ resume: "codex-thread-old" }), options());
    const resumed = (await logged()).find(
      (e) => e.received === "thread/resume",
    );
    assert.equal(resumed.params.threadId, "codex-thread-old");
    assert.equal(resumed.params.approvalPolicy, "untrusted");
    assert.equal(
      foundry.sent(claimPath("finish"))[0].session_id,
      "codex-thread-old",
    );
    const said = (await logged()).find((e) => e.received === "turn/start");
    assert.equal(said.params.input[0].text, "Which ontologies do I have?");

    foundry.calls = [];
    env.FAKE_CODEX_SCENARIO = "lost_session";
    const { writeFile } = await import("node:fs/promises");
    await writeFile(log, "");
    await runTurn(
      codexTurn({
        resume: "codex-thread-gone",
        history: "The person: Hi\n\nYou: Hello.",
      }),
      options(),
    );
    const entries = await logged();
    assert.ok(
      entries.some((e) => e.received === "thread/start"),
      "afresh",
    );
    const prompt = entries.find((e) => e.received === "turn/start").params
      .input[0].text;
    assert.ok(
      prompt.startsWith("The person: Hi"),
      "afresh, it is told the thread",
    );
    assert.match(
      foundry.sent(claimPath("finish"))[0].session_id,
      /^codex-thread-\d+$/,
    );
  });

  for (const [scenario, end] of [
    ["signed_out", { end: "failed", failure: "signed_out" }],
    ["rate_limited", { end: "failed", failure: "rate_limited" }],
    [
      "mcp_failed",
      {
        end: "failed",
        failure: "cli_error",
        detail: "Codex couldn't reach Foundry's tools",
      },
    ],
  ] as const) {
    it(`reports ${scenario} as Foundry words it`, async () => {
      env.FAKE_CODEX_SCENARIO = scenario;
      await runTurn(codexTurn(), options());
      const [finished] = foundry.sent(claimPath("finish"));
      assert.deepEqual(
        { ...finished, steps: undefined, session_id: undefined },
        { ...end, steps: undefined, session_id: undefined },
      );
    });
  }

  for (const [scenario, keys] of [
    ["managed", "features.shell_tool"],
    ["managed_approval", "approval_policy"],
  ] as const)
    it(`runs nothing when a managed configuration overrides what the helper sets (${scenario})`, async () => {
      env.FAKE_CODEX_SCENARIO = scenario;
      assert.equal(await runTurn(codexTurn(), options()), "failed: cli_error");
      const [finished] = foundry.sent(claimPath("finish"));
      assert.equal(finished.detail, unheldDetail([keys]));
      const received = (await logged()).map((e) => e.received);
      assert.ok(!received.includes("turn/start"), "the model is never called");
      assert.equal(
        received.includes("thread/start"),
        scenario === "managed_approval",
        "a configuration that doesn't hold starts no thread",
      );
    });

  it("runs nothing on a Codex older than the floor, whatever Foundry was last told", async () => {
    env.FAKE_CODEX_VERSION = "0.168.9";
    assert.equal(await runTurn(codexTurn(), options()), "failed: cli_error");
    const [finished] = foundry.sent(claimPath("finish"));
    assert.equal(
      finished.detail,
      `Codex 0.168.9 is older than ${MIN_CODEX}, the oldest Foundry runs: update it`,
    );
    assert.ok(!(await logged()).some((e) => e.received === "thread/start"));
  });

  it("says why Codex didn't start, in its own words", async () => {
    env.FAKE_CODEX_SCENARIO = "broken_config";
    await runTurn(codexTurn(), options());
    const [finished] = foundry.sent(claimPath("finish"));
    assert.equal(
      finished.failure,
      "cli_error",
      "its stderr's words don't make it signed out",
    );
    assert.match(finished.detail, /^Codex exited \(1\): /);
    assert.match(finished.detail, /duplicate key `mcp_servers.x`/);
  });

  it("stops at its steps, and says so", async () => {
    env.FAKE_CODEX_SCENARIO = "many_steps";
    const outcome = await runTurn(codexTurn({ max_steps: 3 }), options());
    assert.equal(outcome, "stopped");
    const [finished] = foundry.sent(claimPath("finish"));
    assert.equal(finished.reason, "max_steps");
    assert.equal(finished.steps, 3);
    assert.ok((await logged()).some((e) => e.received === "turn/interrupt"));
  });

  it("reports a Codex that crashed or isn't there", async () => {
    env.FAKE_CODEX_SCENARIO = "crash";
    await runTurn(codexTurn(), options());
    const crashed = foundry.sent(claimPath("finish"))[0];
    assert.equal(crashed.end, "failed");
    assert.equal(crashed.failure, "cli_error");

    foundry.calls = [];
    await runTurn(codexTurn(), options({ codex: join(dir, "no-such-codex") }));
    assert.deepEqual(foundry.sent(claimPath("finish")), [
      { end: "failed", failure: "not_installed", steps: 0 },
    ]);
  });

  it("stops Codex at once when Foundry takes the turn back", async () => {
    env.FAKE_CODEX_SCENARIO = "slow";
    foundry.lost.add(turn().claim_id);
    const started = Date.now();
    const outcome = await runTurn(codexTurn(), options({ renewMs: 50 }));
    assert.equal(outcome, "stopped: turn_lost");
    assert.ok(Date.now() - started < 10_000);
    assert.deepEqual(foundry.sent(claimPath("finish")), []);
  });

  it("stops Codex at once when Foundry takes the turn back while its tools start", async () => {
    env.FAKE_CODEX_SCENARIO = "mcp_starting";
    foundry.lost.add(turn().claim_id);
    const started = Date.now();
    const outcome = await runTurn(codexTurn(), options({ renewMs: 50 }));
    assert.equal(outcome, "stopped: turn_lost");
    assert.ok(Date.now() - started < 10_000);
    assert.deepEqual(foundry.sent(claimPath("finish")), []);
  });

  it("runs a runtime the helper doesn't as not installed", async () => {
    await runTurn(turn({ runtime: "claude_code" }), options());
    assert.deepEqual(foundry.sent(claimPath("finish")), [
      { end: "failed", failure: "not_installed", steps: 0 },
    ]);
  });
});

describe("Codex's account and sessions", () => {
  it("says the ChatGPT plan Codex is signed in on, and its version", async () => {
    assert.deepEqual(await checkCodex(FAKE_CODEX, env), {
      runtime: "codex",
      state: "signed_in",
      subscription: "plus",
      version: "0.169.0",
    });
    env.FAKE_CODEX_ACCOUNT = JSON.stringify({
      account: null,
      requiresOpenaiAuth: true,
    });
    env.FAKE_CODEX_VERSION = "0.150.2";
    assert.deepEqual(await checkCodex(FAKE_CODEX, env), {
      runtime: "codex",
      state: "signed_out",
      version: "0.150.2",
    });
    assert.deepEqual(await checkCodex(join(dir, "none"), env), {
      runtime: "codex",
      state: "unknown",
    });
    env.FAKE_CODEX_SCENARIO = "crash";
    env.FAKE_CODEX_ACCOUNT = "";
    // It starts, says its version, then dies before account/read.
    const crashed = await checkCodex(FAKE_CODEX, env);
    assert.equal(crashed.runtime, "codex");
  });

  it("lists the models Codex offers its plan, page by page, as Foundry keeps them", async () => {
    env.FAKE_CODEX_MODELS = JSON.stringify(MODELS);
    assert.deepEqual(await checkCodex(FAKE_CODEX, env), {
      runtime: "codex",
      state: "signed_in",
      subscription: "plus",
      version: "0.169.0",
      models: [
        {
          id: "gpt-6",
          label: "GPT-6",
          efforts: ["low", "medium", "high"],
          default: true,
        },
        { id: "gpt-6-mini", label: "GPT-6 mini", efforts: ["low"] },
      ],
    });
    const lists = (await logged()).filter((e) => e.received === "model/list");
    assert.deepEqual(
      lists.map((e) => e.params.cursor ?? null),
      [null, "2"],
      "every page",
    );
    // The default is the model a fresh thread runs: the one config.toml names.
    env.FAKE_CODEX_CONFIG = JSON.stringify({ model: "gpt-6-mini" });
    const configured = await checkCodex(FAKE_CODEX, env);
    assert.deepEqual(
      configured.state === "signed_in" &&
        configured.models?.map((m) => [m.id, m.default ?? false]),
      [
        ["gpt-6", false],
        ["gpt-6-mini", true],
      ],
    );
    delete env.FAKE_CODEX_CONFIG;
    env.FAKE_CODEX_ACCOUNT = JSON.stringify({
      account: null,
      requiresOpenaiAuth: true,
    });
    assert.deepEqual(
      await checkCodex(FAKE_CODEX, env),
      { runtime: "codex", state: "signed_out", version: "0.169.0" },
      "a Codex signed out offers no model",
    );
  });

  it("reads Codex's model rows without trust, and what a turn tells turn/start", () => {
    assert.deepEqual(
      codexModels([
        { id: "a-id", model: "a", displayName: "A" },
        { id: "b" },
        { model: "c", hidden: true },
        null as any,
        {
          model: "d",
          supportedReasoningEfforts: [
            null as any,
            { reasoningEffort: 3 as any },
          ],
        },
      ]),
      [
        { id: "a", label: "A", efforts: [] },
        { id: "b", label: "b", efforts: [] },
        { id: "d", label: "d", efforts: [] },
      ],
      "by the model name turn/start takes, else its id; hidden ones left out",
    );
    assert.deepEqual(
      codexPick({}, true, []),
      {},
      "nothing listed: as the thread had",
    );
    assert.deepEqual(codexPick({ model: "x" }, true, MODELS), { model: "x" });
    assert.deepEqual(codexPick({ effort: "high" }, false, MODELS), {
      effort: "high",
    });
    // On a resumed thread, what a fresh one runs: the configuration's model
    // and effort, else model/list's default at its own.
    const mini = { model: "gpt-6-mini", effort: "low" };
    assert.deepEqual(codexPick({}, true, MODELS, mini), mini);
    assert.deepEqual(codexPick({}, false, MODELS, mini), {}, "fresh: unasked");
    assert.deepEqual(
      codexPick({}, true, MODELS, { effort: "high" }),
      { model: "gpt-6", effort: "high" },
      "an effort configured for the default model",
    );
    assert.deepEqual(
      codexPick({}, true, MODELS, { model: "gpt-6-mini" }),
      { model: "gpt-6-mini", effort: "minimal" },
      "a model configured without an effort: at its own default",
    );
    assert.deepEqual(
      codexPick({ model: "gpt-6" }, true, MODELS, mini),
      { model: "gpt-6", effort: "medium" },
      "another model picked: its own default, not the configuration's",
    );
    assert.deepEqual(codexPick({ effort: "high" }, true, MODELS, mini), {
      model: "gpt-6-mini",
      effort: "high",
    });
    assert.deepEqual(
      codexPick({}, true, [], mini),
      mini,
      "nothing listed: the configuration still says",
    );
    // A fresh thread given another model without an effort: its own default
    // effort, not the configuration's, which is the default model's.
    assert.deepEqual(codexPick({ model: "gpt-6" }, false, MODELS, mini), {
      model: "gpt-6",
      effort: "medium",
    });
    assert.deepEqual(
      codexPick({ model: "gpt-6-mini" }, false, MODELS, { effort: "high" }),
      { model: "gpt-6-mini", effort: "minimal" },
      "the configuration's effort is model/list's default's",
    );
    assert.deepEqual(
      codexPick({ model: "gpt-6-mini" }, false, MODELS, mini),
      { model: "gpt-6-mini" },
      "the configuration's model: its effort applies unasked",
    );
    assert.deepEqual(
      codexPick({ model: "gpt-6" }, false, MODELS, { effort: "high" }),
      { model: "gpt-6" },
      "model/list's default with no model configured: the same",
    );
    assert.deepEqual(
      codexPick({ model: "gpt-6" }, false, [], mini),
      { model: "gpt-6" },
      "nothing listed: unasked",
    );
    // Read without trust.
    assert.deepEqual(
      codexDefaults({ model: "gpt-6", model_reasoning_effort: "high" }),
      { model: "gpt-6", effort: "high" },
    );
    assert.deepEqual(
      codexDefaults({
        model: "gpt-6",
        model_reasoning_effort: "high",
        profile: "fast",
        profiles: { fast: { model: "gpt-6-mini" } },
      }),
      { model: "gpt-6-mini", effort: "high" },
      "the profile's, over the top level's",
    );
    for (const bad of [
      undefined,
      null,
      "gpt-6",
      { model: 3, model_reasoning_effort: "" },
      { profile: "gone", profiles: null },
    ])
      assert.deepEqual(codexDefaults(bad), {}, JSON.stringify(bad));
    assert.deepEqual(
      codexModels(MODELS, { model: "gpt-6-mini" }).map((m) => m.default),
      [undefined, true],
      "the configuration's model is the default",
    );
    assert.deepEqual(
      codexModels(MODELS, { model: "gpt-5-codex" }).map((m) => m.default),
      [undefined, undefined],
      "a configured model it hides: no default, not model/list's",
    );
  });

  it("tells a ChatGPT plan from another sign-in, or none", () => {
    assert.deepEqual(
      codexAccount(
        { account: { type: "chatgpt", planType: "pro" } },
        "0.170.0",
      ),
      {
        runtime: "codex",
        state: "signed_in",
        subscription: "pro",
        version: "0.170.0",
      },
    );
    assert.deepEqual(
      codexAccount({ account: { type: "chatgpt", planType: "unknown" } }),
      { runtime: "codex", state: "signed_in" },
    );
    assert.deepEqual(codexAccount({ account: { type: "apiKey" } }), {
      runtime: "codex",
      state: "signed_in",
    });
    assert.deepEqual(
      codexAccount({
        account: { type: "chatgpt", planType: "x\n".repeat(40) },
      }),
      {
        runtime: "codex",
        state: "signed_in",
        subscription: "x".repeat(32),
      },
    );
    assert.deepEqual(
      codexAccount({ account: null, requiresOpenaiAuth: true }),
      { runtime: "codex", state: "signed_out" },
    );
    assert.deepEqual(
      codexAccount({ account: null, requiresOpenaiAuth: false }),
      {
        runtime: "codex",
        state: "signed_in",
      },
      "a provider of the person's that needs no OpenAI sign-in",
    );
  });

  it("deletes Codex's threads of a thread once it is gone", async () => {
    const t = { workspaceId: "ws-1", threadId: "thread-1" };
    await runTurn(codexTurn(), options());
    const sessions = codexSessions(FAKE_CODEX, env);
    const kept = await sessions.list(await threadDir(t, env));
    assert.equal(kept.length, 1);
    const lists = (await logged()).filter((e) => e.received === "thread/list");
    assert.deepEqual(
      lists.map((e) => e.params.archived),
      [false, true],
      "archived threads are listed too",
    );
    assert.ok(
      lists.every((e) =>
        ["subAgent", "subAgentThreadSpawn", "exec", "appServer"].every((k) =>
          e.params.sourceKinds.includes(k),
        ),
      ),
      "a sub-agent's threads are listed with the rest",
    );
    await forgetThread(t, [sessions], env);
    assert.deepEqual(
      await sessions.list(join(dir, "state", "threads", "ws-1", "thread-1")),
      [],
    );
  });

  it("asks a Codex too old to run again soon, so an update shows within a minute", async () => {
    env.FAKE_CODEX_VERSION = "0.150.0";
    const stop = new AbortController();
    const serving = serve({ ...options(), signal: stop.signal, recheckMs: 50 });
    await new Promise((r) => setTimeout(r, 300));
    env.FAKE_CODEX_VERSION = "0.169.0";
    const claimed = () =>
      foundry
        .sent("/agent-host/claim")
        .some((c) => c.accounts?.[0]?.version === "0.169.0");
    for (let i = 0; i < 200 && !claimed(); i++)
      await new Promise((r) => setTimeout(r, 25));
    stop.abort();
    await serving;
    assert.equal(
      foundry.sent("/agent-host/hello")[0].accounts[0].version,
      "0.150.0",
    );
    assert.ok(claimed(), "a later claim says the updated version");
  });

  it("offers Codex with its account when it runs", async () => {
    foundry.queue = [codexTurn()];
    const stop = new AbortController();
    const serving = serve({ ...options(), signal: stop.signal });
    for (
      let i = 0;
      i < 200 && foundry.sent(claimPath("finish")).length === 0;
      i++
    )
      await new Promise((r) => setTimeout(r, 25));
    stop.abort();
    await serving;
    assert.deepEqual(foundry.sent("/agent-host/hello"), [
      {
        runtimes: ["codex"],
        version: VERSION,
        accounts: [
          {
            runtime: "codex",
            state: "signed_in",
            subscription: "plus",
            version: "0.169.0",
          },
        ],
      },
    ]);
  });

  it("says what stands in the way of Codex", async () => {
    await savePaired(
      {
        foundry: foundry.url,
        hostId: "host-1",
        name: "Ada's Mac",
        token: "hxh_token",
      },
      configPath(env),
    );
    let checks = await doctor({ codex: FAKE_CODEX, env });
    assert.deepEqual(
      checks.filter((c) => !c.ok),
      [],
      JSON.stringify(checks),
    );
    assert.ok(checks.some((c) => c.what === `Codex 0.169.0 (${FAKE_CODEX})`));
    assert.ok(
      checks.some(
        (c) => c.what === "Signed in to Codex on a ChatGPT plus plan",
      ),
    );
    assert.deepEqual(foundry.sent("/agent-host/hello").at(-1)?.runtimes, [
      "codex",
    ]);

    env.FAKE_CODEX_VERSION = "0.150.0";
    env.FAKE_CODEX_ACCOUNT = JSON.stringify({
      account: { type: "apiKey" },
      requiresOpenaiAuth: true,
    });
    checks = await doctor({ codex: FAKE_CODEX, env });
    assert.deepEqual(
      checks.filter((c) => !c.ok).map((c) => c.what),
      [
        `Codex 0.150.0 is older than ${MIN_CODEX}, the oldest Foundry runs (${FAKE_CODEX})`,
        "Signed in to Codex, but not with a ChatGPT plan",
      ],
    );
    checks = await doctor({ env });
    assert.ok(
      checks.some((c) => !c.ok && c.what === "Claude Code or Codex installed"),
    );

    delete env.FAKE_CODEX_VERSION;
    delete env.FAKE_CODEX_ACCOUNT;
    for (const [scenario, key] of [
      ["managed", "features.shell_tool"],
      ["managed_approval", "approval_policy"],
    ]) {
      env.FAKE_CODEX_SCENARIO = scenario;
      checks = await doctor({ codex: FAKE_CODEX, env });
      assert.deepEqual(
        checks.filter((c) => !c.ok).map((c) => c.what),
        [
          `Codex runs as Foundry sets it: your configuration turns back on ${key}`,
        ],
      );
    }
  });
});

describe("Codex's rules", () => {
  it("answers no to everything Codex asks but Foundry's own tool calls", () => {
    const toolCall = (serverName: string) => ({
      serverName,
      _meta: { codex_approval_kind: "mcp_tool_call" },
    });
    assert.deepEqual(answer("item/commandExecution/requestApproval", {}), {
      result: { decision: "decline" },
    });
    assert.deepEqual(answer("item/fileChange/requestApproval", {}), {
      result: { decision: "decline" },
    });
    assert.deepEqual(answer("item/permissions/requestApproval", {}), {
      result: { permissions: {}, scope: "turn" },
    });
    for (const m of ["execCommandApproval", "applyPatchApproval"])
      assert.ok(
        "denied" in
          (answer(m, {}) as { result: { decision: object } }).result.decision,
      );
    assert.equal(
      (answer("mcpServer/elicitation/request", toolCall(CODEX_SERVER)) as any)
        .result.action,
      "accept",
    );
    assert.equal(
      (answer("mcpServer/elicitation/request", toolCall("personal")) as any)
        .result.action,
      "decline",
    );
    assert.equal(
      (
        answer("mcpServer/elicitation/request", {
          serverName: CODEX_SERVER,
          mode: "url",
          _meta: null,
        }) as any
      ).result.action,
      "decline",
      "Foundry's server asks nothing else of the person",
    );
    for (const m of [
      "item/tool/requestUserInput",
      "item/tool/call",
      "account/chatgptAuthTokens/refresh",
      "attestation/generate",
    ])
      assert.equal((answer(m, {}) as any).error.code, -32601, m);
  });

  it("reads back every setting the helper makes, and nothing held is unheld", () => {
    const held = {} as Record<string, any>;
    for (const [k, v] of LOCKED) {
      const path = k.split(".");
      let o = held;
      for (const p of path.slice(0, -1)) o = o[p] ??= {};
      o[path.at(-1)!] = v;
    }
    const thread = {
      approvalPolicy: "untrusted",
      sandbox: { type: "readOnly", networkAccess: false },
      approvalsReviewer: "user",
    };
    assert.deepEqual(unheld(held, thread), []);
    for (const k of [
      "agents.enabled",
      "features.multi_agent",
      "features.multi_agent_v2",
      "features.shell_tool",
      "features.unified_exec",
    ])
      assert.ok(
        LOCKED.some(([l]) => l === k),
        `${k} is turned off`,
      );
    assert.deepEqual(
      unheld({ ...held, agents: { enabled: true }, web_search: "live" }),
      ["web_search", "agents.enabled"],
    );
    assert.deepEqual(
      unheld({ ...held, features: null }).length,
      LOCKED.filter(([k]) => k.startsWith("features.")).length,
    );
    assert.deepEqual(
      unheld(undefined, {
        approvalPolicy: { granular: {} },
        sandbox: { type: "dangerFullAccess" },
        approvalsReviewer: "auto_review",
      }),
      ["approval_policy", "sandbox_mode", "approvals_reviewer"],
    );
    assert.deepEqual(unheld(undefined, null), [
      "approval_policy",
      "sandbox_mode",
      "approvals_reviewer",
    ]);
    assert.ok(
      codexConfig("http://x/mcp").includes("agents.enabled=false") &&
        codexConfig("http://x/mcp").includes('web_search="disabled"'),
    );
  });

  it("compares versions, a prerelease below its release", () => {
    assert.ok(atLeast("0.169.0", "0.169.0"));
    assert.ok(atLeast("0.170.1", "0.169.0"));
    assert.ok(atLeast("1.0.0", "0.169.0"));
    assert.ok(!atLeast("0.168.9", "0.169.0"));
    assert.ok(!atLeast("0.169.0-alpha.3", "0.169.0"));
    assert.ok(atLeast("0.170.0-alpha.3", "0.169.0"));
    assert.ok(!atLeast("garbage", "0.169.0"));
  });

  it("words Codex's failures", () => {
    assert.deepEqual(codexFailure({ codexErrorInfo: "usageLimitExceeded" }), {
      end: "failed",
      failure: "rate_limited",
    });
    assert.deepEqual(codexFailure({ codexErrorInfo: "unauthorized" }), {
      end: "failed",
      failure: "signed_out",
    });
    assert.deepEqual(
      codexFailure({ codexErrorInfo: "contextWindowExceeded" }),
      { end: "stopped", reason: "context" },
    );
    assert.deepEqual(
      codexFailure({
        codexErrorInfo: { httpConnectionFailed: { httpStatusCode: 401 } },
        message: "401 Unauthorized",
      }),
      {
        end: "failed",
        failure: "signed_out",
      },
    );
    assert.deepEqual(codexFailure({ message: "boom" }), {
      end: "failed",
      failure: "cli_error",
      detail: "boom",
    });
  });

  it("names the token's variable and Foundry's server as Foundry does", async () => {
    const host = await readFile(
      new URL("../../backend/agent/host.go", import.meta.url),
      "utf8",
    );
    assert.match(host, new RegExp(`CodexMCPServer\\s*=\\s*"${CODEX_SERVER}"`));
    assert.match(
      host,
      new RegExp(
        `MinCodexVersion\\s*=\\s*"${MIN_CODEX.replaceAll(".", "\\.")}"`,
      ),
    );
    assert.ok(
      codexConfig("http://x/mcp").some((c) =>
        c.includes(`bearer_token_env_var="${TOKEN_ENV}"`),
      ),
    );
  });

  it("installs with the person's Codex and CODEX_HOME", () => {
    const s = service(
      { codex: "/opt/codex" },
      { PATH: "/bin", HOME: "/home/ada", CODEX_HOME: "/home/ada/.cx" },
    );
    assert.equal(s.codex, "/opt/codex");
    assert.equal(s.codexHome, "/home/ada/.cx");
    assert.equal(s.claude, undefined);
    assert.equal(
      service(
        { claude: "/opt/claude" },
        { PATH: "/bin", HOME: "/h", CODEX_HOME: "/x" },
      ).codexHome,
      undefined,
    );
  });
});
