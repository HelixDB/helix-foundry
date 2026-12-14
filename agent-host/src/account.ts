// What the person's Claude Code is signed in to, as Foundry's owner sees it
// in Settings › AI models: the helper asks its CLI as it starts, every
// CHECK_MS after, and takes a turn that failed signed out at its word.

import {
  query,
  type AccountInfo,
  type ModelInfo,
  type SDKUserMessage,
} from "@anthropic-ai/claude-agent-sdk";

import { cliEnv, type Query } from "./claude.ts";
import type { Account, Model } from "./foundry.ts";
import { offered } from "./runtime.ts";

/** How often a running helper asks its CLI again. */
export const CHECK_MS = 10 * 60_000;
/** How long the CLI has to say who it is. */
export const ASK_MS = 30_000;
/** A subscription's name as Foundry keeps it: printable, at most 32 bytes. */
const MAX_SUBSCRIPTION = 32;

/** What Claude Code says as it starts: whom it is signed in as, and the models it offers them. */
export type Started = { account: AccountInfo; models: ModelInfo[] };

/** Whom Claude Code is signed in as, and its models, as it says when it starts. */
export async function signedIn(
  claude: string,
  env: NodeJS.ProcessEnv,
  run: Query = query,
  ms = ASK_MS,
): Promise<Started> {
  // A prompt that never comes: the CLI starts, signs in and says who it is.
  const never = new Promise<never>(() => {});
  async function* prompt(): AsyncGenerator<SDKUserMessage> {
    yield await never;
  }
  const abort = new AbortController();
  const q = run({
    prompt: prompt(),
    options: {
      pathToClaudeCodeExecutable: claude,
      tools: [],
      settingSources: [],
      strictMcpConfig: true,
      mcpServers: {},
      persistSession: false,
      abortController: abort,
      env: cliEnv(env),
      stderr: () => {},
    },
  });
  let timer: NodeJS.Timeout | undefined;
  try {
    const init = await Promise.race([
      q.initializationResult(),
      new Promise<never>((_, reject) => {
        timer = setTimeout(
          () => reject(new Error(`Claude Code didn't start in ${ms / 1000} s`)),
          ms,
        );
      }),
    ]);
    return {
      account: init.account ?? {},
      models: Array.isArray(init.models) ? init.models : [],
    };
  } finally {
    clearTimeout(timer);
    abort.abort();
    q.close();
  }
}

/**
 * The CLI's account as Foundry is told it: on a subscription (its plan),
 * signed in some other way (an API account, whose turns don't bill the
 * subscription), or signed out. A key Claude Code signs in with
 * (apiKeySource) outranks its subscription login, so a plan reported beside
 * one is never taken as the account its turns bill. Signed in, it lists the
 * models the CLI started with (claudeModels), when it listed any.
 *
 * @example
 * claudeAccount({ subscriptionType: "max", email: "ada@example.com" });
 * // { runtime: "claude_code", state: "signed_in", subscription: "max" }
 * claudeAccount({ subscriptionType: "max", apiKeySource: "ANTHROPIC_API_KEY" });
 * // { runtime: "claude_code", state: "signed_in" }: the key bills, not the plan
 * claudeAccount({}); // { runtime: "claude_code", state: "signed_out" }
 */
export function claudeAccount(
  info: AccountInfo,
  rows: ModelInfo[] = [],
): Account {
  const models = claudeModels(rows);
  const listed = models.length ? { models } : {};
  const source = (s?: string) => !!s && s !== "none";
  const keyed = source(info.apiKeySource);
  const plan = [...(keyed ? "" : (info.subscriptionType ?? ""))]
    // Printable ASCII, so 32 characters are at most Foundry's 32 bytes.
    .filter((c) => c >= " " && c <= "~")
    .join("")
    .slice(0, MAX_SUBSCRIPTION);
  if (plan)
    return {
      runtime: "claude_code",
      state: "signed_in",
      subscription: plan,
      ...listed,
    };
  return info.email || source(info.tokenSource) || source(info.apiKeySource)
    ? { runtime: "claude_code", state: "signed_in", ...listed }
    : { runtime: "claude_code", state: "signed_out" };
}

/**
 * The row of Claude Code's model list that is its default: the model it
 * runs with no --model (initializationResult's row whose value is
 * "default"). A turn that picks it is started without one.
 */
export const CLAUDE_DEFAULT = "default";

/**
 * Claude Code's models as Foundry is told them, from the list it starts
 * with (SDKControlInitializeResponse.models): each row's value (what
 * Options.model takes), its displayName, the efforts of its
 * supportedEffortLevels Foundry offers when it supportsEffort, and its
 * default row (CLAUDE_DEFAULT). A row the CLI shows but won't run
 * (disabled, not in the SDK's types) is left out. Read without trust.
 *
 * @example
 * claudeModels([{ value: "default", displayName: "Default (recommended)", description: "", supportsEffort: true, supportedEffortLevels: ["low", "medium", "high", "xhigh", "max"] }]);
 * // [{ id: "default", label: "Default (recommended)", efforts: ["low", "medium", "high"], default: true }]
 */
export function claudeModels(rows: ModelInfo[]): Model[] {
  return offered(
    rows
      .filter(
        (r) =>
          r && typeof r.value === "string" && !("disabled" in r && r.disabled),
      )
      .map((r) => ({
        id: r.value,
        label: typeof r.displayName === "string" ? r.displayName : r.value,
        efforts:
          r.supportsEffort && Array.isArray(r.supportedEffortLevels)
            ? (r.supportedEffortLevels as Model["efforts"])
            : [],
        default: r.value === CLAUDE_DEFAULT,
      })),
  );
}

/** Claude Code's account: unknown when its CLI didn't start. */
export async function checkAccount(
  claude: string,
  env: NodeJS.ProcessEnv,
  run?: Query,
): Promise<Account> {
  try {
    const started = await signedIn(claude, env, run);
    return claudeAccount(started.account, started.models);
  } catch {
    return { runtime: "claude_code", state: "unknown" };
  }
}
