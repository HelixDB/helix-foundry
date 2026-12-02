import { spawn, spawnSync } from "node:child_process";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

// scripts/findings-record.sh: its arguments, and what it answers the spec's `day-ready` with. It runs from a copy in a
// temp tree holding the inputs it checks for, against a fake `mysql` that answers with the rows the test writes.

let tree = "";
const script = () => join(tree, "scripts", "findings-record.sh");
const run = (args: string[], env: Record<string, string> = {}) =>
  spawnSync("sh", [script(), ...args], {
    env: { ...process.env, ...env },
    encoding: "utf8",
  });

beforeEach(() => {
  tree = mkdtempSync(join(tmpdir(), "record-script-"));
  mkdirSync(join(tree, "scripts"));
  copyFileSync(join(process.cwd(), "scripts/findings-record.sh"), script());
  for (const f of [
    "local/acme/eval/anchor.sql",
    "local/acme/eval/anchor+7d.sql",
    "local/acme/eval/eval-v1.json",
    "tests/findings/vc/vc.sql",
    "tests/findings/vc/planted.json",
    "backend/sample/vc.json",
  ]) {
    mkdirSync(join(tree, f, ".."), { recursive: true });
    writeFileSync(join(tree, f), "");
  }
});
afterEach(() => rmSync(tree, { recursive: true, force: true }));

describe("the planted variant the harness confirms first", () => {
  it("is passed to the spec when named, and shown in the dry run", () => {
    const r = run(["--dry-run", "--fixture", "vc", "--ai", "model"], {
      FINDINGS_RECORD_CONFIRM_FIRST: "V6",
      ANTHROPIC_API_KEY: "x",
    });
    expect(r.status).toBe(0);
    expect(r.stdout).toContain("FINDINGS_RECORD_CONFIRM_FIRST=V6 ");
    expect(
      run(["--dry-run", "--fixture", "vc"], {
        FINDINGS_RECORD_CONFIRM_FIRST: "",
      }).stdout,
    ).not.toContain("CONFIRM_FIRST");
  });
  it("is forwarded into the stack the script starts", () => {
    expect(readFileSync(script(), "utf8")).toMatch(
      /FOUNDRY_STACK_PASS=[^\n]*FINDINGS_RECORD_CONFIRM_FIRST/,
    );
  });
  it("is V6 or V7", () => {
    const r = run(["--dry-run", "--fixture", "vc"], {
      FINDINGS_RECORD_CONFIRM_FIRST: "V8",
    });
    expect(r.status).toBe(64);
    expect(r.stderr).toContain("FINDINGS_RECORD_CONFIRM_FIRST is V6 or V7");
  });
});

describe("the snapshots to record", () => {
  it("are named to the spec, and only those", () => {
    const r = run(["--dry-run", "--fixture", "vc", "--snapshots", "vc+7d"]);
    expect(r.status).toBe(0);
    expect(r.stdout).toContain("FINDINGS_RECORD_SNAPSHOTS=vc+7d ");
    expect(run(["--dry-run", "--fixture", "vc"]).stdout).toContain(
      "FINDINGS_RECORD_SNAPSHOTS=vc,vc+7d,vc+14d ",
    );
  });
  it("are refused when unknown, out of order or at 5k", () => {
    expect(run(["--dry-run", "--snapshots", "vc+21d"]).status).toBe(64);
    expect(run(["--dry-run", "--snapshots", "vc+14d,vc"]).status).toBe(64);
    expect(
      run([
        "--dry-run",
        "--fixture",
        "vc",
        "--scale",
        "5k",
        "--snapshots",
        "vc",
      ]).status,
    ).toBe(64);
  });
});

describe("the path a recording is made on", () => {
  it("is told to the assembler, which keeps the model path's Acme recording out of the no-AI one's directory", () => {
    const line = (args: string[]) =>
      run(["--dry-run", "--fixture", "acme", ...args]).stdout;
    expect(line(["--ai", "model"])).toContain("record --dump ../");
    expect(line(["--ai", "model"])).toContain("--ai model --engine");
    expect(line([])).toContain("--ai none --engine");
  });
});

describe("the day's room, which the recording waits for and never makes", () => {
  let dump = "";
  let rows = "";
  const env = () => ({
    FINDINGS_RECORD_SERVE_ONLY: "1",
    FINDINGS_RECORD_DUMP_DIR: dump,
    FINDINGS_RECORD_MYSQL: `cat >/dev/null; cat ${rows}`,
    FINDINGS_RECORD_DAY_POLL: "1",
  });
  const ask = () =>
    writeFileSync(join(dump, "day-1.day-ready"), '{"workspaceId":"ws1"}');
  beforeEach(() => {
    dump = join(tree, "dump");
    mkdirSync(dump);
    rows = join(tree, "rows");
    ask();
  });

  it("answers at once on a day with nothing used", () => {
    writeFileSync(rows, "0\t0\n");
    expect(run([], env()).status).toBe(0);
    expect(existsSync(join(dump, "day-1.day-done"))).toBe(true);
  });
  it("answers when the dearest load so far still fits", () => {
    writeFileSync(rows, "10000\t2500\n"); // needs 3,750
    expect(run([], env()).status).toBe(0);
    expect(existsSync(join(dump, "day-1.day-done"))).toBe(true);
  });
  it("answers on an empty day even for a load dearer than the bound", () => {
    writeFileSync(rows, "0\t30000\n");
    expect(run([], env()).status).toBe(0);
  });
  it("waits while the next load would pass the bound, and goes on when the day has changed", async () => {
    writeFileSync(rows, "18000\t2500\n"); // needs 3,750: 21,750 > 20,000
    const child = spawn("sh", [script()], {
      env: { ...process.env, ...env() },
    });
    let out = "";
    child.stdout.on("data", (d) => (out += d));
    await new Promise((r) => setTimeout(r, 1500));
    expect(existsSync(join(dump, "day-1.day-done"))).toBe(false);
    expect(out).toContain("waiting for the day to change");
    writeFileSync(rows, "0\t2500\n"); // the day changed
    const code = await new Promise((r) => child.on("close", r));
    expect(code).toBe(0);
    expect(existsSync(join(dump, "day-1.day-done"))).toBe(true);
  }, 20_000);
  it("is not answered when the database does not answer", () => {
    writeFileSync(rows, "");
    const r = run([], { ...env(), FINDINGS_RECORD_MYSQL: "exit 3" });
    expect(r.status).not.toBe(0);
    expect(existsSync(join(dump, "day-1.day-done"))).toBe(false);
  });
});

describe("what it dumps and how it reads the stack's MySQL", () => {
  it("dumps the identities a detector finding rests on", () => {
    const dump = join(tree, "dump");
    mkdirSync(dump);
    writeFileSync(join(dump, "p1.ready"), '{"ontologyId":"ont1"}');
    const sql = join(tree, "sql");
    const r = run([], {
      FINDINGS_RECORD_DUMP_ONLY: "p1",
      FINDINGS_RECORD_DUMP_DIR: dump,
      FINDINGS_RECORD_MYSQL: `cat >>${sql}`,
    });
    expect(r.status).toBe(0);
    expect(readFileSync(sql, "utf8")).toContain("'identities', identities");
    expect(existsSync(join(dump, "p1.done"))).toBe(true);
  });
  it("dumps each hunt goal's stored criteria and their revision, which say what state its coverage is of", () => {
    const dump = join(tree, "dump");
    mkdirSync(dump);
    writeFileSync(join(dump, "p1.ready"), '{"ontologyId":"ont1"}');
    const sql = join(tree, "sql");
    run([], {
      FINDINGS_RECORD_DUMP_ONLY: "p1",
      FINDINGS_RECORD_DUMP_DIR: dump,
      FINDINGS_RECORD_MYSQL: `cat >>${sql}`,
    });
    expect(readFileSync(sql, "utf8")).toContain(
      "'criteria', criteria_json, 'criteria_rev', criteria_rev",
    );
  });
  it("talks to the MySQL container in utf8mb4, so a finding's text keeps its non-Latin-1 characters", () => {
    const bin = join(tree, "bin");
    mkdirSync(bin);
    const seen = join(tree, "docker-args");
    writeFileSync(
      join(bin, "docker"),
      `#!/bin/sh\ncase "$1" in ps) echo abc ;; *) echo "$@" >>${seen}; cat >/dev/null; printf '0\\t0\\n' ;; esac\n`,
    );
    chmodSync(join(bin, "docker"), 0o755);
    const dump = join(tree, "dump");
    mkdirSync(dump);
    writeFileSync(join(dump, "day-1.day-ready"), '{"workspaceId":"ws1"}');
    const r = run([], {
      FINDINGS_RECORD_SERVE_ONLY: "1",
      FINDINGS_RECORD_DUMP_DIR: dump,
      PATH: `${bin}:${process.env.PATH}`,
    });
    expect(r.status).toBe(0);
    expect(readFileSync(seen, "utf8")).toContain(
      "mysql --default-character-set=utf8mb4",
    );
  });
});
