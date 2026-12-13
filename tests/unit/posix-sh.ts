import { spawnSync } from "node:child_process";
import { dirname, resolve } from "node:path";

/**
 * Adds SystemRoot on Windows so a stripped environment can still load system
 * DLLs when starting a POSIX shell.
 */
export const posixShellEnv = (
  extra: Record<string, string | undefined> = {},
): NodeJS.ProcessEnv =>
  ({
    ...(process.platform === "win32" && process.env.SystemRoot
      ? { SystemRoot: process.env.SystemRoot }
      : {}),
    ...extra,
  }) as unknown as NodeJS.ProcessEnv;

// On Windows, a working POSIX shell: sh on PATH, or Git for Windows' sh.exe
// beside git.exe; undefined when none runs.
const windowsSh = (): string | undefined => {
  const where = spawnSync("where.exe", ["git"], { encoding: "utf8" });
  const gitPath =
    where.status === 0 ? where.stdout.split(/\r?\n/)[0]?.trim() : "";
  const beside = gitPath
    ? [
        resolve(dirname(gitPath), "../bin/sh.exe"),
        resolve(dirname(gitPath), "../usr/bin/sh.exe"),
      ]
    : [];
  const probeEnv = posixShellEnv({ NODE_ENV: "test", PATH: "/nonexistent" });
  return ["sh", ...beside].find((candidate) => {
    const probe = spawnSync(candidate, ["-c", "printf ok"], {
      env: probeEnv,
      encoding: "utf8",
    });
    return probe.status === 0 && probe.stdout === "ok";
  });
};

const found = process.platform === "win32" ? windowsSh() : "/bin/sh";

// The shell tests spawn. Elsewhere it is /bin/sh, never probed, so a broken
// shell fails its tests instead of skipping them.
export const posixSh: string = found ?? "sh";

// Only on Windows without a POSIX shell: the tests that spawn one skip.
export const noPosixSh = found === undefined;
