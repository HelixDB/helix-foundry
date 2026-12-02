import { spawnSync } from "node:child_process";
import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

// tests/stack/slots/final: the job each fund recording starts, against a fake ssh that writes its arguments down and a
// sync that does nothing.

let tree = "";
beforeEach(() => {
  tree = mkdtempSync(join(tmpdir(), "slots-final-"));
  mkdirSync(join(tree, "env"));
  mkdirSync(join(tree, "bin"));
  writeFileSync(join(tree, "env", "ddslotsync"), "#!/bin/sh\nexit 0\n");
  writeFileSync(
    join(tree, "bin", "ssh"),
    `#!/bin/sh\necho "$@" >> "${join(tree, "ssh.log")}"\n`,
  );
  chmodSync(join(tree, "env", "ddslotsync"), 0o755);
  chmodSync(join(tree, "bin", "ssh"), 0o755);
});
afterEach(() => rmSync(tree, { recursive: true, force: true }));

const jobOf = (task: string) => {
  const r = spawnSync(
    "bash",
    [join(process.cwd(), "tests/stack/slots/final"), task, "b", "wt"],
    {
      env: {
        ...process.env,
        PATH: `${join(tree, "bin")}:${process.env.PATH}`,
        FINAL_WTROOT: tree,
      },
      encoding: "utf8",
    },
  );
  expect(r.status, r.stderr).toBe(0);
  return readFileSync(join(tree, "ssh.log"), "utf8")
    .split("\n")
    .find((l) => l.includes(`rec-${task}`))!;
};

describe("the model recordings of the fund's snapshots", () => {
  it("confirm V7 first at the base, V6 first a week on, and the hunter's order two weeks on", () => {
    expect(jobOf("vc-model-base")).toContain(
      "FINDINGS_RECORD_CONFIRM_FIRST=V7 sh tests/stack/slots/record.sh vc model vc-model-base --snapshots vc",
    );
    expect(jobOf("vc-model-7d")).toContain(
      "FINDINGS_RECORD_CONFIRM_FIRST=V6 sh tests/stack/slots/record.sh vc model vc-model-7d --snapshots vc+7d",
    );
    expect(jobOf("vc-model-14d")).not.toContain("CONFIRM_FIRST");
  });
  it("leave the no-AI recordings as they were", () => {
    for (const t of ["vc-noai-base", "vc-noai-7d", "vc-noai-14d"])
      expect(jobOf(t)).not.toContain("CONFIRM_FIRST");
  });
});
