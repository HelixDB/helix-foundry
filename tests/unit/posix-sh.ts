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

// A working POSIX shell (/bin/sh, sh on PATH, or Git for Windows' sh.exe
// beside git.exe), or null when none can run in this environment.
export const posixSh: string | null = (() => {
  const candidates = ["/bin/sh", "sh"];
  if (process.platform === "win32") {
    const where = spawnSync("where.exe", ["git"], { encoding: "utf8" });
    const gitPath =
      where.status === 0 ? where.stdout.split(/\r?\n/)[0]?.trim() : "";
    if (gitPath) {
      const dir = dirname(gitPath);
      candidates.push(
        resolve(dir, "../bin/sh.exe"),
        resolve(dir, "../usr/bin/sh.exe"),
      );
    }
  }
  const probeEnv = posixShellEnv({ NODE_ENV: "test", PATH: "/nonexistent" });
  for (const candidate of candidates) {
    const probe = spawnSync(candidate, ["-c", "printf ok"], {
      env: probeEnv,
      encoding: "utf8",
    });
    if (probe.status === 0 && probe.stdout === "ok") return candidate;
  }
  return null;
})();
