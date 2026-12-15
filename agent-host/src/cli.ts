#!/usr/bin/env node
// foundry-agent-host: runs a local Helix Foundry install's Assistant on the
// Claude Code or Codex you are signed in to on this computer.
//
//   pair <code> [--foundry URL] [--name NAME]   pair with the code Foundry showed
//   run [--claude PATH] [--codex PATH] [--concurrency N]
//                                               run the Assistant's turns
//   install [--claude PATH] [--codex PATH] [--dry-run]
//                                               keep it running (launchd, systemd)
//   doctor [--claude PATH] [--codex PATH]       say what stands in the way

import { hostname } from "node:os";
import { parseArgs } from "node:util";

import { claudeCli, keyWarning } from "./claude.ts";
import { codexCli } from "./codex.ts";
import { configPath, loadPaired, savePaired } from "./config.ts";
import { doctor } from "./doctor.ts";
import { findCli } from "./find.ts";
import { Foundry, type Runtime } from "./foundry.ts";
import { install, service } from "./install.ts";
import { serve } from "./run.ts";
import type { Cli } from "./runtime.ts";
import { VERSION, invoke } from "./version.ts";

const USAGE = `foundry-agent-host ${VERSION}: Helix Foundry's Assistant on your Claude or ChatGPT subscription

  pair <code> [--foundry URL] [--name NAME]   pair with the code Foundry showed (default http://127.0.0.1:8081)
  run [--claude PATH] [--codex PATH] [--concurrency N]
                                              run the Assistant's turns until stopped
  install [--claude PATH] [--codex PATH] [--dry-run]
                                              keep it running at login (launchd on macOS, systemd on Linux)
  doctor [--claude PATH] [--codex PATH]       say what stands in the way
`;

const NONE =
  "Neither Claude Code nor Codex is installed here, or on PATH: install one, or name it with --claude <path> or --codex <path>.";

/** The CLIs found here (each named one, else looked for): at least one, or undefined. */
async function found(values: {
  claude?: string;
  codex?: string;
}): Promise<{ claude?: string; codex?: string } | undefined> {
  const claude = await findCli("claude", values.claude);
  const codex = await findCli("codex", values.codex);
  return claude || codex ? { claude, codex } : undefined;
}

/** The runtimes of the CLIs found. */
const runtimes = (f: { claude?: string; codex?: string }): Runtime[] => [
  ...(f.claude ? (["claude_code"] as const) : []),
  ...(f.codex ? (["codex"] as const) : []),
];

async function main(argv: string[]): Promise<number> {
  const { values, positionals } = parseArgs({
    args: argv,
    allowPositionals: true,
    options: {
      foundry: { type: "string" },
      name: { type: "string" },
      claude: { type: "string" },
      codex: { type: "string" },
      concurrency: { type: "string" },
      "dry-run": { type: "boolean" },
      version: { type: "boolean" },
      help: { type: "boolean" },
    },
  });
  const [command, ...rest] = positionals;
  if (values.version) {
    console.log(VERSION);
    return 0;
  }
  switch (command) {
    case "pair": {
      const code = rest[0];
      if (!code?.startsWith("hxp_")) {
        console.error("pair takes the code Foundry showed: hxp_…");
        return 2;
      }
      const clis = await found(values);
      if (!clis) {
        console.error(NONE);
        return 1;
      }
      const base = values.foundry ?? "http://127.0.0.1:8081";
      const name = values.name ?? hostname();
      const paired = await new Foundry(base).pair({
        code,
        name,
        runtimes: runtimes(clis),
        version: VERSION,
        platform: `${process.platform}-${process.arch}`,
      });
      await savePaired({
        foundry: base,
        hostId: paired.host_id,
        name,
        token: paired.token,
      });
      console.log(
        `Paired with Foundry at ${base} as ${name}. Now start it: ${invoke("install")} keeps it running at every login, or ${invoke("run")} runs it here.`,
      );
      return 0;
    }
    case "run": {
      const paired = await loadPaired();
      if (!paired) {
        console.error(
          `Not paired (${configPath()}): make a code in Foundry, Settings › AI models, and run the pair command it shows first.`,
        );
        return 1;
      }
      const clis = await found(values);
      if (!clis) {
        console.error(NONE);
        return 1;
      }
      const concurrency = Math.min(
        4,
        Math.max(1, Number(values.concurrency ?? "1") || 1),
      );
      const stop = new AbortController();
      for (const signal of ["SIGINT", "SIGTERM"] as const)
        process.once(signal, () => stop.abort());
      const env = process.env;
      const log = (line: string) =>
        console.log(`${new Date().toISOString()} ${line}`);
      const key = clis.claude ? keyWarning(env) : undefined;
      if (key) log(key);
      const served = await serve({
        foundry: new Foundry(paired.foundry, paired.token),
        clis: [
          ...(clis.claude ? [claudeCli(clis.claude, env)] : []),
          ...(clis.codex ? [codexCli(clis.codex, env)] : []),
        ] satisfies Cli[],
        version: VERSION,
        concurrency,
        signal: stop.signal,
        log,
      });
      // Revoked, it ends cleanly: its service isn't started again (only
      // pairing again would get it anywhere).
      if (served === "revoked")
        log(
          `Stopped: make a code in Foundry, Settings › AI models, run the pair command it shows, then ${invoke("run")} or ${invoke("install")} again.`,
        );
      return 0;
    }
    case "install": {
      const clis = await found(values);
      if (!clis) {
        console.error(NONE);
        return 1;
      }
      if (!values["dry-run"] && !(await loadPaired())) {
        console.error(
          "Pair first: make a code in Foundry, Settings › AI models, and run the pair command it shows.",
        );
        return 1;
      }
      const done = await install(service(clis), {
        dryRun: values["dry-run"],
      });
      console.log(
        values["dry-run"]
          ? `${done.file}\n\n${done.body}`
          : `Installed ${done.file}: the helper runs now, and at every login.`,
      );
      return 0;
    }
    case "doctor": {
      const checks = await doctor({
        claude: values.claude,
        codex: values.codex,
      });
      for (const c of checks)
        console.log(
          `${c.ok ? "ok     " : "problem"}  ${c.what}${!c.ok && c.fix ? `\n         ${c.fix}` : ""}`,
        );
      return checks.every((c) => c.ok) ? 0 : 1;
    }
    default:
      (command && !values.help ? console.error : console.log)(USAGE);
      return command && !values.help ? 2 : 0;
  }
}

// The SDK warns that allowedTools shadows canUseTool: the helper keeps
// canUseTool on purpose, a second guard that denies what allowedTools
// doesn't name (claude.ts), so that warning is dropped.
process.removeAllListeners("warning");
process.on("warning", (w) => {
  if ((w as { code?: string }).code !== "CLAUDE_SDK_CAN_USE_TOOL_SHADOWED")
    console.warn(`${w.name}: ${w.message}`);
});

main(process.argv.slice(2)).then(
  (code) => process.exit(code),
  (e) => {
    console.error((e as Error).message);
    process.exit(1);
  },
);
