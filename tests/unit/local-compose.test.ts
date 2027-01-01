import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, dirname, join } from "node:path";
import { parseEnv } from "node:util";
import { afterAll, describe, expect, it } from "vitest";
import { noPosixSh, posixSh, posixShellEnv } from "./posix-sh";

// local/compose.yaml as Compose reads it: a fresh clone runs with nothing
// set, its secrets written once into a volume (init-secrets) that every
// service reads its own from, and an install from before (its local/.env
// from setup.sh) keeps its own. The AI default: foundry refuses default
// settings without a provider ("foundry.ai.default has settings but no
// provider"), so an empty FOUNDRY_AI_PROVIDER must pass none of the others,
// whatever .env still sets; empty, foundry finds one (the shell's
// ANTHROPIC_API_KEY and OPENAI_API_KEY pass to it), and "none" is none.
// tests/stack/run.sh's "none", its Claude and its Bedrock empty every other
// kind's field, which foundry refuses ("FOUNDRY_AI_BASE_URL is not used
// by anthropic"). Needs Docker Compose, which reads the file without a
// daemon.

const compose =
  spawnSync("docker", ["compose", "version"], { encoding: "utf8" }).status ===
  0;
const dir = mkdtempSync(join(tmpdir(), "foundry-compose-"));
afterAll(() => rmSync(dir, { recursive: true, force: true }));

// The secrets an install set up with setup.sh has in its local/.env.
const SECRETS = {
  FOUNDRY_LOCAL_TOKEN: "t",
  FOUNDRY_S3_SECRET: "s",
  FOUNDRY_MYSQL_PASSWORD: "m",
  FOUNDRY_CONNECTOR_KEY: "c",
};
// What setup.sh wrote for Claude.
const CLAUDE = {
  FOUNDRY_AI_PROVIDER: "anthropic",
  FOUNDRY_AI_API_KEY: "sk-ant-api03-test",
  FOUNDRY_AI_DRAFT_MODEL: "claude-opus-5-5",
  FOUNDRY_AI_ASK_MODEL: "claude-sonnet-5-5",
  FOUNDRY_AI_EXTRACT_MODEL: "claude-haiku-5-5",
  FOUNDRY_AI_VERIFY_MODEL: "claude-sonnet-5-5",
};
// What setup.sh wrote for an OpenAI-compatible server without a key.
const COMPATIBLE = {
  FOUNDRY_AI_PROVIDER: "openai_compatible",
  FOUNDRY_AI_BASE_URL: "'http://host.docker.internal:1234/v1'",
  FOUNDRY_AI_API: "chat_completions",
  FOUNDRY_AI_MODEL: "'qwen/qwen3-8b'",
};

/**
 * foundry's HELIX_FOUNDRY__AI__DEFAULT__* for an .env of `vars`, run from a
 * shell exporting `shell`, whose values win over the file's.
 */
function aiDefault(
  vars: Record<string, string>,
  shell: Record<string, string> = {},
) {
  const environment = composed(vars, undefined, shell).services.foundry
    .environment as Record<string, string>;
  return Object.fromEntries(
    Object.entries(environment)
      .filter(([k]) => k.startsWith("HELIX_FOUNDRY__AI__DEFAULT__"))
      .map(([k, v]) => [k.slice("HELIX_FOUNDRY__AI__DEFAULT__".length), v]),
  );
}

/**
 * The project Compose reads from `files` and an .env of `vars`, run from a
 * shell exporting `shell`.
 */
function composed(
  vars: Record<string, string>,
  files = ["local/compose.yaml"],
  shell: Record<string, string> = {},
): {
  name: string;
  services: Record<string, any>;
  volumes?: Record<string, { name: string }>;
} {
  const env = join(dir, `${Math.random().toString(36).slice(2)}.env`);
  writeFileSync(
    env,
    Object.entries(vars)
      .map(([k, v]) => `${k}=${v}`)
      .join("\n"),
  );
  // Only this file and `shell`: neither local/.env nor this process's
  // FOUNDRY_* count.
  const run = spawnSync(
    "docker",
    [
      "compose",
      ...files.flatMap((f) => ["-f", f]),
      "--env-file",
      env,
      "config",
      "--format",
      "json",
    ],
    {
      encoding: "utf8",
      env: {
        PATH: process.env.PATH,
        HOME: process.env.HOME,
        // Where the compose plugin may be.
        ...(process.env.DOCKER_CONFIG && {
          DOCKER_CONFIG: process.env.DOCKER_CONFIG,
        }),
        ...shell,
      } as unknown as NodeJS.ProcessEnv,
    },
  );
  expect(run.status, run.stderr).toBe(0);
  return JSON.parse(run.stdout);
}

/** The provider tests/stack/run.sh's flags give the install, or none. */
type StackProvider = "claude" | "bedrock" | "none";

/** The FOUNDRY_AI_* tests/stack/run.sh exports for `provider`. */
function stackShell(provider: StackProvider) {
  // The one top-level if … fi that chooses the install's provider, whatever
  // order its branches are in.
  const block = [
    ...readFileSync("tests/stack/run.sh", "utf8").matchAll(
      /^if [\s\S]*?^fi$/gm,
    ),
  ]
    .map(([text]) => text)
    .find((text) => text.includes("FOUNDRY_AI_PROVIDER=none"));
  expect(block, "run.sh's provider block").toBeDefined();
  for (const flag of ["FOUNDRY_STACK_MODELS", "FOUNDRY_STACK_BEDROCK"]) {
    expect(block, `run.sh's ${flag} branch`).toMatch(
      new RegExp(`^(?:el)?if \\[ -n "\\$\\{${flag}:-\\}" \\]; then$`, "m"),
    );
  }
  const run = spawnSync(posixSh, ["-c", `${block}\nenv`], {
    encoding: "utf8",
    env: posixShellEnv({
      PATH: [dirname(posixSh), process.env.PATH]
        .filter(Boolean)
        .join(delimiter),
      FOUNDRY_STACK_MODELS: provider === "claude" ? "1" : "",
      FOUNDRY_STACK_BEDROCK: provider === "bedrock" ? "1" : "",
      ANTHROPIC_API_KEY: "sk-ant-api03-stack",
      // Given, so the block reads no secret from AWS.
      FOUNDRY_BEDROCK_API_KEY: "ABSKc3RhY2s=",
      FOUNDRY_BEDROCK_REGION: "us-west-2",
    }),
  });
  expect(run.status, run.stderr).toBe(0);
  return Object.fromEntries(
    run.stdout
      .split(/\r?\n/)
      .filter((line) => line.startsWith("FOUNDRY_AI_"))
      .map((line) => line.split(/=(.*)/).slice(0, 2) as [string, string]),
  );
}

const NONE = {
  PROVIDER: "",
  API_KEY: "",
  BASE_URL: "",
  REGION: "",
  ENDPOINT: "",
  API: "",
  CONTEXT_TOKENS: "",
  MODELS__DRAFT: "",
  MODELS__ASK: "",
  MODELS__EXTRACT: "",
  MODELS__VERIFY: "",
};

describe.skipIf(!compose)("local/compose.yaml's AI default", () => {
  it("passes an .env's Claude as written", () => {
    expect(aiDefault(CLAUDE)).toEqual({
      ...NONE,
      PROVIDER: "anthropic",
      API_KEY: "sk-ant-api03-test",
      MODELS__DRAFT: "claude-opus-5-5",
      MODELS__ASK: "claude-sonnet-5-5",
      MODELS__EXTRACT: "claude-haiku-5-5",
      MODELS__VERIFY: "claude-sonnet-5-5",
    });
  });

  it("passes an .env's OpenAI-compatible server as written", () => {
    expect(aiDefault(COMPATIBLE)).toEqual({
      ...NONE,
      PROVIDER: "openai_compatible",
      BASE_URL: "http://host.docker.internal:1234/v1",
      API: "chat_completions",
      MODELS__DRAFT: "qwen/qwen3-8b",
      MODELS__ASK: "qwen/qwen3-8b",
      MODELS__EXTRACT: "qwen/qwen3-8b",
      MODELS__VERIFY: "qwen/qwen3-8b",
    });
    expect(
      aiDefault({
        FOUNDRY_AI_PROVIDER: "openai_compatible",
        FOUNDRY_AI_API_KEY: "'sk-local-0123'",
        FOUNDRY_AI_BASE_URL: "'https://llm.example.com/v1'",
        FOUNDRY_AI_API: "responses",
        FOUNDRY_AI_MODEL: "'qwen3-32b'",
      }),
    ).toMatchObject({
      API_KEY: "sk-local-0123",
      API: "responses",
    });
  });

  it("passes an .env's Amazon Bedrock as written", () => {
    expect(
      aiDefault({
        FOUNDRY_AI_PROVIDER: "bedrock",
        FOUNDRY_AI_REGION: "eu-west-1",
        FOUNDRY_AI_API_KEY: "ABSKdGVzdA==",
        FOUNDRY_AI_MODEL: "eu.anthropic.claude-sonnet-5-5",
      }),
    ).toEqual({
      ...NONE,
      PROVIDER: "bedrock",
      REGION: "eu-west-1",
      API_KEY: "ABSKdGVzdA==",
      MODELS__DRAFT: "eu.anthropic.claude-sonnet-5-5",
      MODELS__ASK: "eu.anthropic.claude-sonnet-5-5",
      MODELS__EXTRACT: "eu.anthropic.claude-sonnet-5-5",
      MODELS__VERIFY: "eu.anthropic.claude-sonnet-5-5",
    });
  });

  it("falls back to FOUNDRY_AI_MODEL for a task without its own", () => {
    expect(
      aiDefault({
        FOUNDRY_AI_PROVIDER: "anthropic",
        FOUNDRY_AI_API_KEY: "k",
        FOUNDRY_AI_MODEL: "claude-sonnet-5-5",
        FOUNDRY_AI_DRAFT_MODEL: "claude-opus-5-5",
      }),
    ).toMatchObject({
      MODELS__DRAFT: "claude-opus-5-5",
      MODELS__ASK: "claude-sonnet-5-5",
      MODELS__EXTRACT: "claude-sonnet-5-5",
      MODELS__VERIFY: "claude-sonnet-5-5",
    });
  });

  it("passes nothing once the provider is emptied, whatever else is set", () => {
    expect(aiDefault({ ...CLAUDE, FOUNDRY_AI_PROVIDER: "" })).toEqual(NONE);
    expect(
      aiDefault({
        FOUNDRY_AI_MODEL: "claude-sonnet-5-5",
        FOUNDRY_AI_BASE_URL: "http://host.docker.internal:11434",
        FOUNDRY_AI_REGION: "us-east-1",
        FOUNDRY_AI_ENDPOINT: "https://acme.openai.azure.com",
        FOUNDRY_AI_API: "chat_completions",
        FOUNDRY_AI_CONTEXT_TOKENS: "131072",
      }),
    ).toEqual(NONE);
  });

  it.skipIf(noPosixSh)(
    "passes run.sh's Claude, Bedrock, or none, alone, whatever kind local/.env holds",
    () => {
      // Every FOUNDRY_AI_* the AI default reads, as another kind would set it.
      const every = Object.fromEntries(
        [
          ...readFileSync("local/compose.yaml", "utf8").matchAll(
            /\$\{(FOUNDRY_AI_[A-Z_]+):-/g,
          ),
        ].map(([, name]) => [name, "x"]),
      );
      expect(Object.keys(every)).toContain("FOUNDRY_AI_BASE_URL");
      for (const env of [CLAUDE, COMPATIBLE, every]) {
        expect(aiDefault(env, stackShell("claude"))).toEqual({
          ...NONE,
          PROVIDER: "anthropic",
          API_KEY: "sk-ant-api03-stack",
          MODELS__DRAFT: "claude-opus-5-5",
          MODELS__ASK: "claude-sonnet-5-5",
          MODELS__EXTRACT: "claude-haiku-5-5",
          MODELS__VERIFY: "claude-sonnet-5-5",
        });
        expect(aiDefault(env, stackShell("bedrock"))).toEqual({
          ...NONE,
          PROVIDER: "bedrock",
          API_KEY: "ABSKc3RhY2s=",
          REGION: "us-west-2",
          MODELS__DRAFT: "us.anthropic.claude-sonnet-5-5",
          MODELS__ASK: "us.anthropic.claude-sonnet-5-5",
          MODELS__EXTRACT: "us.anthropic.claude-haiku-5-5",
          MODELS__VERIFY: "us.anthropic.claude-sonnet-5-5",
        });
        expect(aiDefault(env, stackShell("none"))).toEqual({
          ...NONE,
          PROVIDER: "none",
        });
      }
    },
  );

  const example = () =>
    Object.fromEntries(
      readFileSync("local/.env.example", "utf8")
        .split("\n")
        .filter((line) => /^[A-Z_]+=/.test(line))
        .map((line) => line.split(/=(.*)/).slice(0, 2) as [string, string]),
    );

  it("passes nothing for .env.example as shipped: every override is commented out", () => {
    expect(example()).toEqual({});
    expect(readFileSync("local/.env.example", "utf8")).toMatch(
      /^# FOUNDRY_AI_PROVIDER=$/m,
    );
    expect(aiDefault(example())).toEqual(NONE);
  });

  // The reads and steps empty while local/.env leaves them out, which foundry
  // reads as unset (its foundry.yaml's hold), the matches a read holds the
  // install's own; set, as it is.
  it("passes the question caps from FOUNDRY_ASK_*, empty when unset", () => {
    const caps = (env: Record<string, string>) =>
      Object.fromEntries(
        Object.entries(
          composed(env).services.foundry.environment as Record<string, string>,
        ).filter(([k]) =>
          [
            "HELIX_FOUNDRY__ASK__MAX_READS",
            "HELIX_FOUNDRY__ASK__MAX_STEPS",
            "HELIX_FOUNDRY__ASK__READ_SCAN_ENTITIES",
          ].includes(k),
        ),
      );
    expect(caps({})).toEqual({
      HELIX_FOUNDRY__ASK__MAX_READS: "",
      HELIX_FOUNDRY__ASK__MAX_STEPS: "",
      HELIX_FOUNDRY__ASK__READ_SCAN_ENTITIES: "1000000",
    });
    expect(
      caps({
        FOUNDRY_ASK_MAX_READS: "8",
        FOUNDRY_ASK_MAX_STEPS: "16",
        FOUNDRY_ASK_READ_SCAN_ENTITIES: "500000",
      }),
    ).toEqual({
      HELIX_FOUNDRY__ASK__MAX_READS: "8",
      HELIX_FOUNDRY__ASK__MAX_STEPS: "16",
      HELIX_FOUNDRY__ASK__READ_SCAN_ENTITIES: "500000",
    });
    expect(readFileSync("local/.env.example", "utf8")).toMatch(
      /^# FOUNDRY_ASK_MAX_READS=24$/m,
    );
  });

  // Foundry's own caps on one run, and none on a month, come from the image;
  // an owner's go through as they wrote them.
  it("passes what a run and a month may spend only when the owner sets it", () => {
    const keys = {
      FOUNDRY_LOAD_MAX_USD: "HELIX_FOUNDRY__GRAPH__MAX_JOB_USD",
      FOUNDRY_DRAFT_MAX_USD: "HELIX_FOUNDRY__ONTOLOGY__AGENT__LIMITS__MAX_USD",
      FOUNDRY_DRAFT_MAX_STEPS:
        "HELIX_FOUNDRY__ONTOLOGY__AGENT__LIMITS__MAX_STEPS",
      FOUNDRY_DRAFT_MAX_SECS:
        "HELIX_FOUNDRY__ONTOLOGY__AGENT__LIMITS__MAX_WALL_SECS",
      FOUNDRY_ASK_MAX_USD: "HELIX_FOUNDRY__ASK__MAX_USD",
      FOUNDRY_ASSISTANT_MAX_USD: "HELIX_FOUNDRY__AGENT__MAX_USD",
      FOUNDRY_ASSISTANT_MAX_STEPS: "HELIX_FOUNDRY__AGENT__MAX_STEPS",
      FOUNDRY_ASSISTANT_MAX_SECS: "HELIX_FOUNDRY__AGENT__MAX_WALL_SECS",
      FOUNDRY_WORKFLOWS_MAX_USD: "HELIX_FOUNDRY__AUTOMATIONS__MAX_USD",
      FOUNDRY_MONTHLY_USD: "HELIX_FOUNDRY__GRAPH__MONTHLY_USD",
      FOUNDRY_ASK_MONTHLY_USD: "HELIX_FOUNDRY__ASK__MONTHLY_USD",
      FOUNDRY_ASSISTANT_MONTHLY_USD: "HELIX_FOUNDRY__AGENT__MONTHLY_USD",
      FOUNDRY_WORKFLOWS_MONTHLY_USD: "HELIX_FOUNDRY__AUTOMATIONS__MONTHLY_USD",
      FOUNDRY_REVIEW_ADVICE_MONTHLY_USD:
        "HELIX_FOUNDRY__REVIEWS__ADVISE__MONTHLY_USD",
    };
    const unset = composed({}).services.foundry.environment;
    for (const [variable, key] of Object.entries(keys)) {
      expect(unset[key], variable).toBe("");
      expect(
        composed({ [variable]: "7.5" }).services.foundry.environment[key],
        variable,
      ).toBe("7.5");
    }
    // Each is in .env.example (a month's empty: Foundry sets none) and in
    // the README's Limits.
    const env = readFileSync("local/.env.example", "utf8"),
      readme = readFileSync("local/README.md", "utf8");
    for (const variable of Object.keys(keys)) {
      expect(env).toMatch(
        new RegExp(
          `^# ${variable}=${variable.endsWith("MONTHLY_USD") ? "" : "\\d+"}$`,
          "m",
        ),
      );
      expect(readme).toContain(`\`${variable}\``);
    }
  });

  it("passes the shell's API keys to foundry, which finds its default", () => {
    const environment = composed({}, undefined, {
      ANTHROPIC_API_KEY: "sk-ant-shell",
      OPENAI_API_KEY: "sk-shell",
    }).services.foundry.environment as Record<string, string>;
    expect(environment).toMatchObject({
      ANTHROPIC_API_KEY: "sk-ant-shell",
      OPENAI_API_KEY: "sk-shell",
      HELIX_FOUNDRY__AI__DEFAULT__PROVIDER: "",
    });
    expect(
      composed({}).services.foundry.environment as Record<string, string>,
    ).toMatchObject({ ANTHROPIC_API_KEY: "", OPENAI_API_KEY: "" });
  });

  // The star prompt's (src/server/github-star.ts), to the site alone.
  it("passes the shell's GitHub token to the site, and no other service", () => {
    const { services } = composed({}, undefined, {
      GH_TOKEN: "gho_shell",
      GITHUB_TOKEN: "ghp_shell",
    });
    expect(services.site.environment).toMatchObject({
      GH_TOKEN: "gho_shell",
      GITHUB_TOKEN: "ghp_shell",
    });
    for (const [name, service] of Object.entries(services))
      if (name !== "site")
        expect(
          Object.keys(service.environment ?? {}).filter((k) =>
            /^(GH|GITHUB)_TOKEN$/.test(k),
          ),
          name,
        ).toEqual([]);
  });

  // An .env written by hand from .env.example, as its comments say: no
  // task keeps another provider's model.
  it("runs every task on FOUNDRY_AI_MODEL in an .env filled in from .env.example", () => {
    expect(
      aiDefault({
        ...example(),
        FOUNDRY_AI_PROVIDER: "ollama",
        FOUNDRY_AI_BASE_URL: "http://host.docker.internal:11434",
        FOUNDRY_AI_MODEL: "qwen3.5:4b",
      }),
    ).toEqual({
      ...NONE,
      PROVIDER: "ollama",
      BASE_URL: "http://host.docker.internal:11434",
      MODELS__DRAFT: "qwen3.5:4b",
      MODELS__ASK: "qwen3.5:4b",
      MODELS__EXTRACT: "qwen3.5:4b",
      MODELS__VERIFY: "qwen3.5:4b",
    });
  });
});

// Nothing to set up: no .env, no variable. The first start writes the
// secrets into the volume (init-secrets, the foundry image's own command),
// adopting an old .env's; every other service waits for it and reads its
// own secret from the volume, read-only.
describe.skipIf(!compose)("local/compose.yaml's secrets", () => {
  // HelixDB's telemetry follows the site's switch (local/README.md).
  it("turns HelixDB's telemetry off with the site's", () => {
    const helix = (vars: Record<string, string>) =>
      composed(vars).services.helix.environment as Record<string, string>;
    expect(helix({ FOUNDRY_TELEMETRY: "off" })).toMatchObject({
      HELIX_TELEMETRY_LEVEL: "off",
      DO_NOT_TRACK: "",
    });
    expect(helix({ FOUNDRY_TELEMETRY: "" })).toMatchObject({
      HELIX_TELEMETRY_LEVEL: "basic",
    });
    expect(helix({ DO_NOT_TRACK: "1" })).toMatchObject({
      HELIX_TELEMETRY_LEVEL: "basic",
      DO_NOT_TRACK: "1",
    });
  });

  it("runs from a fresh clone with nothing set", () => {
    const { services, volumes } = composed({});
    expect(Object.keys(services).sort()).toEqual([
      "acme-db",
      "foundry",
      "helix",
      "helix-ready",
      "init-secrets",
      "mysql",
      "ontology-agent",
      "pod",
      "site",
      "storage",
    ]);
    expect(volumes).toHaveProperty("secrets");
    expect(readFileSync("local/compose.yaml", "utf8")).not.toMatch(/:\?/);
  });

  it("writes them first, in the foundry image, offline, once each start", () => {
    const { services } = composed({});
    const init = services["init-secrets"];
    expect(init.image).toBe(services.foundry.image);
    expect(init.user).toBe("0:0");
    expect(init.command).toEqual([
      "init-secrets",
      "--dir",
      "/secrets",
      "--owner",
      "65532:65532",
      "--reader",
      "site-token=1000",
      "--reader",
      "mysql-password=999",
    ]);
    expect(init.network_mode).toBe("none");
    expect(init.restart).toBe("no");
    expect(init.healthcheck.disable).toBe(true);
    expect(init.volumes).toEqual([
      expect.objectContaining({
        type: "volume",
        source: "secrets",
        target: "/secrets",
      }),
    ]);
    expect(init.volumes[0].read_only).toBeFalsy();
    // Nothing to adopt, so it makes them.
    expect(init.environment).toEqual({
      FOUNDRY_LOCAL_TOKEN: "",
      FOUNDRY_S3_SECRET: "",
      FOUNDRY_MYSQL_PASSWORD: "",
      FOUNDRY_CONNECTOR_KEY: "",
      FOUNDRY_SMTP_PASSWORD: "",
    });
    for (const [name, service] of Object.entries(services)) {
      if (name === "init-secrets") continue;
      expect(service.depends_on?.["init-secrets"]?.condition, name).toBe(
        "service_completed_successfully",
      );
    }
  });

  // HelixDB's image has no shell or curl to check itself: foundry starts
  // once the foundry image's curl finds it ready, so no load is claimed
  // while it opens its store and refuses connections.
  it("starts foundry once HelixDB answers ready", () => {
    const { services } = composed({});
    const ready = services["helix-ready"];
    expect(ready.image).toBe(services.foundry.image);
    expect(ready.entrypoint[0]).toBe("curl");
    expect(ready.entrypoint).toContain("--retry-all-errors");
    expect(ready.entrypoint.at(-1)).toBe("http://helix:8080/readyz");
    expect(
      ready.entrypoint[ready.entrypoint.indexOf("--retry-max-time") + 1],
    ).toBe("1800");
    expect(ready.network_mode).toBeUndefined();
    expect(ready.restart).toBe("no");
    expect(ready.healthcheck.disable).toBe(true);
    expect(ready.depends_on.helix.condition).toBe("service_started");
    expect(services.foundry.depends_on["helix-ready"].condition).toBe(
      "service_completed_successfully",
    );
    expect(services.foundry.depends_on).not.toHaveProperty("helix");
  });

  it("adopts an old install's secrets from its .env", () => {
    expect(composed(SECRETS).services["init-secrets"].environment).toEqual({
      FOUNDRY_LOCAL_TOKEN: "t",
      FOUNDRY_S3_SECRET: "s",
      FOUNDRY_MYSQL_PASSWORD: "m",
      FOUNDRY_CONNECTOR_KEY: "c",
      FOUNDRY_SMTP_PASSWORD: "",
    });
  });

  // The SMTP server's password is the owner's to give: init-secrets writes
  // it into the volume, and foundry never sees it in its environment.
  it("passes SMTP from FOUNDRY_SMTP_*, its password to init-secrets alone", () => {
    const { services } = composed({
      FOUNDRY_SMTP_HOST: "smtp.example.com",
      FOUNDRY_SMTP_PORT: "465",
      FOUNDRY_SMTP_TLS: "tls",
      FOUNDRY_SMTP_USERNAME: "foundry@example.com",
      FOUNDRY_SMTP_PASSWORD: "app-password",
      FOUNDRY_SMTP_FROM: "Foundry <foundry@example.com>",
      FOUNDRY_SMTP_TO: "ada@example.com",
    });
    expect(services["init-secrets"].environment.FOUNDRY_SMTP_PASSWORD).toBe(
      "app-password",
    );
    expect(services.foundry.environment).toMatchObject({
      HELIX_LOCAL__MAIL__HOST: "smtp.example.com",
      HELIX_LOCAL__MAIL__PORT: "465",
      HELIX_LOCAL__MAIL__TLS: "tls",
      HELIX_LOCAL__MAIL__USERNAME: "foundry@example.com",
      HELIX_LOCAL__MAIL__FROM: "Foundry <foundry@example.com>",
      HELIX_LOCAL__MAIL__TO: "ada@example.com",
    });
    for (const [name, service] of Object.entries(services)) {
      if (name === "init-secrets") continue;
      expect(
        JSON.stringify(service.environment ?? {}),
        `${name} sees the password`,
      ).not.toContain("app-password");
    }
    // Unset, every one is empty: foundry sends no email.
    const off = composed({}).services.foundry.environment;
    for (const key of Object.keys(off).filter((k) =>
      k.startsWith("HELIX_LOCAL__MAIL__"),
    ))
      expect(off[key], key).toBe("");
  });

  it("gives each service its own, from the volume, read-only", () => {
    const { services } = composed(SECRETS);
    const secrets = (name: string) =>
      (services[name].volumes as { source: string; read_only?: boolean }[])
        .filter((v) => v.source === "secrets")
        .map((v) => v.read_only);
    for (const name of ["foundry", "site", "mysql", "storage"])
      expect(secrets(name), name).toEqual([true]);
    for (const name of ["ontology-agent", "helix", "pod"])
      expect(
        services[name].volumes?.some(
          (v: { source: string }) => v.source === "secrets",
        ) ?? false,
        name,
      ).toBe(false);
    // No secret from the .env: an old one's values reach the volume alone.
    // The .env may turn usage analytics off (local/README.md), and the
    // shell's GitHub token stars the repository when asked.
    expect(services.site.environment).toEqual({
      HELIX_WFE_ORIGIN: "http://pod:8081",
      FOUNDRY_ORIGIN: "http://localhost:3000",
      FOUNDRY_LOCAL_TOKEN_FILE: "/secrets/site-token",
      FOUNDRY_TELEMETRY: "",
      DO_NOT_TRACK: "",
      GH_TOKEN: "",
      GITHUB_TOKEN: "",
    });
    expect(services.helix.environment).toEqual({
      HELIX_DATA_DIR: "/var/lib/helix",
      // Writes wait 10 ms for the WAL's flush, each flush still fsynced.
      HELIX_WAL_FLUSH_INTERVAL_MS: "10",
      HELIX_TELEMETRY_LEVEL: "basic",
      DO_NOT_TRACK: "",
    });
    expect(services.mysql.environment).toEqual({
      MYSQL_RANDOM_ROOT_PASSWORD: "yes",
      MYSQL_DATABASE: "helix",
      MYSQL_USER: "helix",
      MYSQL_PASSWORD_FILE: "/secrets/mysql-password",
    });
    expect(services.mysql.healthcheck.test.join(" ")).toContain(
      "$(cat /secrets/mysql-password)",
    );
    expect(services.storage.environment ?? {}).toEqual({});
    // Compose keeps the file's $$, which the container's shell reads as $.
    expect(services.storage.command[0]).toMatch(
      /^secret=\$\$\(cat \/secrets\/s3-secret\) && \[ -n "\$\$secret" \]/,
    );
  });
});

// local/beta.env, what README's "The beta" runs: dev's images, on volumes of
// their own, so trying one never migrates a release's data.
describe.skipIf(!compose)("local/beta.env", () => {
  const beta = parseEnv(readFileSync("local/beta.env", "utf8")) as Record<
    string,
    string
  >;

  it("runs the site and foundry from the beta, and the rest as the release does", () => {
    const { services } = composed(beta);
    const release = composed({}).services;
    expect(services.site.image).toBe("ghcr.io/helixdb/foundry-site:beta");
    for (const name of ["foundry", "init-secrets"])
      expect(services[name].image).toBe("ghcr.io/helixdb/foundry:beta");
    // beta-images.yml checks that this agent speaks the backend's contract.
    expect(services["ontology-agent"].image).toMatch(
      /^ghcr\.io\/helixdb\/ontology-agent:(\d+\.\d+\.\d+|beta-[0-9a-f]{12})@sha256:[0-9a-f]{64}$/,
    );
    for (const name of ["helix", "mysql", "storage"])
      expect(services[name].image).toBe(release[name].image);
  });

  // A release's helper that met the beta on its port would be refused, delete
  // its threads' sessions and stop.
  it("answers on another port than a release's install", () => {
    const published = (vars: Record<string, string>): string[] =>
      composed(vars)
        .services.pod.ports.filter((port: any) => port.target === 8081)
        .map((port: any) => port.published);
    expect(published({})).toEqual(["8081"]);
    expect(published(beta)).toEqual(["8082"]);
    expect(composed(beta).services.foundry.environment).toMatchObject({
      HELIX_LOCAL__MCP_PORT: "8082",
    });
  });

  it("shares no volume with a release's install", () => {
    const volumes = (vars: Record<string, string>) =>
      Object.values(composed(vars).volumes ?? {}).map((v) => v.name);
    expect(composed(beta).name).toBe("helix-foundry-beta");
    expect(volumes(beta).length).toBe(volumes({}).length);
    for (const name of volumes(beta))
      expect(name).toMatch(/^helix-foundry-beta_/);
    for (const name of volumes({})) expect(volumes(beta)).not.toContain(name);
  });
});

// The foundry service: the standalone image (Foundry's API, its directory
// and its workers in one process) in the pod's namespace, given the secrets
// directory and the AI default alone, and healthy once its readiness probe
// answers on the pod's loopback.
describe.skipIf(!compose)("local/compose.yaml's foundry", () => {
  it("runs the foundry image, FOUNDRY_IMAGE's when set", () => {
    expect(composed({}).services.foundry.image).toMatch(
      /^ghcr\.io\/helixdb\/foundry:\d+\.\d+\.\d+@sha256:[0-9a-f]{64}$/,
    );
    expect(
      composed({ FOUNDRY_IMAGE: "ghcr.io/helixdb/foundry:1.2.3" }).services
        .foundry.image,
    ).toBe("ghcr.io/helixdb/foundry:1.2.3");
  });

  // An override is used as given, a plain tag too: tests/stack/run.sh runs
  // helix-foundry/{site,foundry}:local this way.
  it("runs every other release image's override as given", () => {
    const { services } = composed({
      FOUNDRY_SITE_IMAGE: "helix-foundry/site:local",
      FOUNDRY_AGENT_IMAGE: "helix-foundry/agent:local",
      FOUNDRY_HELIX_IMAGE: "helix-foundry/helix:local",
    });
    expect(services.site.image).toBe("helix-foundry/site:local");
    expect(services["ontology-agent"].image).toBe("helix-foundry/agent:local");
    expect(services.helix.image).toBe("helix-foundry/helix:local");
  });

  it("passes the secrets directory, the store, the API keys, the AI default and its extras, review advice, the question caps, the limits and email, nothing else", () => {
    const { services } = composed(SECRETS);
    const foundry = services.foundry;
    const environment = foundry.environment as Record<string, string>;
    expect(
      Object.keys(environment)
        .filter(
          (k) =>
            !k.startsWith("HELIX_FOUNDRY__AI__DEFAULT__") &&
            !k.startsWith("HELIX_FOUNDRY__AI__EXTRA__") &&
            !k.startsWith("HELIX_FOUNDRY__REVIEWS__ADVISE__"),
        )
        .sort(),
    ).toEqual([
      "ANTHROPIC_API_KEY",
      "HELIX_DB_DSN",
      "HELIX_FOUNDRY__AGENT__MAX_STEPS",
      "HELIX_FOUNDRY__AGENT__MAX_USD",
      "HELIX_FOUNDRY__AGENT__MAX_WALL_SECS",
      "HELIX_FOUNDRY__AGENT__MONTHLY_USD",
      "HELIX_FOUNDRY__ASK__HELIX_TIMEOUT_SECS",
      "HELIX_FOUNDRY__ASK__LEASE",
      "HELIX_FOUNDRY__ASK__MAX_READS",
      "HELIX_FOUNDRY__ASK__MAX_STEPS",
      "HELIX_FOUNDRY__ASK__MAX_USD",
      "HELIX_FOUNDRY__ASK__MONTHLY_USD",
      "HELIX_FOUNDRY__ASK__READ_SCAN_ENTITIES",
      "HELIX_FOUNDRY__ASK__READ_WALL_MS",
      "HELIX_FOUNDRY__AUTOMATIONS__MAX_USD",
      "HELIX_FOUNDRY__AUTOMATIONS__MONTHLY_USD",
      "HELIX_FOUNDRY__GRAPH__AGENT__CACHE_KEEP_BYTES",
      "HELIX_FOUNDRY__GRAPH__AGENT__MAX_WORK_BYTES",
      "HELIX_FOUNDRY__GRAPH__CONCURRENCY",
      "HELIX_FOUNDRY__GRAPH__DOCUMENTS_IN_FLIGHT",
      "HELIX_FOUNDRY__GRAPH__HELIX_TIMEOUT_SECS",
      "HELIX_FOUNDRY__GRAPH__LEASE",
      "HELIX_FOUNDRY__GRAPH__MAX_JOB_USD",
      "HELIX_FOUNDRY__GRAPH__MAX_RUNNING_PER_WORKSPACE",
      "HELIX_FOUNDRY__GRAPH__MONTHLY_USD",
      "HELIX_FOUNDRY__GRAPH__RETRY_BACKOFF",
      "HELIX_FOUNDRY__GRAPH__TIMEOUT",
      "HELIX_FOUNDRY__ONTOLOGY__AGENT__CACHE_KEEP_BYTES",
      "HELIX_FOUNDRY__ONTOLOGY__AGENT__LIMITS__MAX_STEPS",
      "HELIX_FOUNDRY__ONTOLOGY__AGENT__LIMITS__MAX_USD",
      "HELIX_FOUNDRY__ONTOLOGY__AGENT__LIMITS__MAX_WALL_SECS",
      "HELIX_FOUNDRY__ONTOLOGY__AGENT__MAX_WORK_BYTES",
      "HELIX_FOUNDRY__SYNC__CONCURRENCY",
      "HELIX_FOUNDRY__SYNC__MAX_ROWS_PER_TABLE",
      "HELIX_FOUNDRY__SYNC__MAX_RUNNING_PER_WORKSPACE",
      "HELIX_FOUNDRY__SYNC__MAX_TABLE_BYTES",
      "HELIX_FOUNDRY__SYNC__TIMEOUT",
      "HELIX_LOCAL__MAIL__FROM",
      "HELIX_LOCAL__MAIL__HOST",
      "HELIX_LOCAL__MAIL__PORT",
      "HELIX_LOCAL__MAIL__TLS",
      "HELIX_LOCAL__MAIL__TO",
      "HELIX_LOCAL__MAIL__USERNAME",
      "HELIX_LOCAL__MCP_PORT",
      "HELIX_LOCAL__S3__ACCESS_KEY_ID",
      "HELIX_LOCAL__S3__ENDPOINT",
      "HELIX_LOCAL__SECRETS_DIR",
      "HELIX_LOCAL__SITE_ORIGIN",
      "OPENAI_API_KEY",
    ]);
    // Agents' links go where the site answers: moving one means moving both.
    expect(environment.HELIX_LOCAL__SITE_ORIGIN).toBe(
      services.site.environment.FOUNDRY_ORIGIN,
    );
    expect(environment).toMatchObject({
      // No password: foundry reads it from the directory.
      HELIX_DB_DSN:
        "helix@tcp(mysql:3306)/helix?parseTime=true&multiStatements=true",
      HELIX_LOCAL__SECRETS_DIR: "/secrets",
      // Review advice is on, with no monthly cap, unless local/.env says so.
      HELIX_FOUNDRY__REVIEWS__ADVISE__ENABLED: "true",
      HELIX_FOUNDRY__REVIEWS__ADVISE__MONTHLY_USD: "",
    });
    expect(
      composed({
        ...SECRETS,
        FOUNDRY_REVIEW_ADVICE: "false",
        FOUNDRY_REVIEW_ADVICE_MONTHLY_USD: "2.5",
      }).services.foundry.environment,
    ).toMatchObject({
      HELIX_FOUNDRY__REVIEWS__ADVISE__ENABLED: "false",
      HELIX_FOUNDRY__REVIEWS__ADVISE__MONTHLY_USD: "2.5",
    });
    expect(foundry.network_mode).toBe("service:pod");
    expect(foundry.healthcheck.test).toEqual([
      "CMD",
      "curl",
      "-fsS",
      "http://127.0.0.1:8083/readyz",
    ]);
    expect(services.site.depends_on.foundry.condition).toBe("service_healthy");
    expect(services.site.environment.HELIX_WFE_ORIGIN).toBe("http://pod:8081");
  });

  // The MCP, HTTP Ask and Founder's helper reach foundry on this
  // machine's loopback alone, where FOUNDRY_MCP_PORT puts it.
  it("publishes MCP, HTTP Ask and the helper's routes on loopback only", () => {
    type Port = { host_ip: string; target: number; published: string };
    const published = (vars: Record<string, string>) =>
      (composed(vars).services.pod.ports as Port[]).find(
        (port) => port.target === 8081,
      );
    expect(published({})).toMatchObject({
      host_ip: "127.0.0.1",
      published: "8081",
    });
    expect(published({ FOUNDRY_MCP_PORT: "9081" })).toMatchObject({
      host_ip: "127.0.0.1",
      published: "9081",
    });
    // foundry is told the port, which the helper's pair command names.
    const told = (vars: Record<string, string>) =>
      (composed(vars).services.foundry.environment as Record<string, string>)
        .HELIX_LOCAL__MCP_PORT;
    expect(told({})).toBe("8081");
    expect(told({ FOUNDRY_MCP_PORT: "9081" })).toBe("9081");
    // The store stays published beside it, as uploads need, and nothing else.
    const ports = composed({}).services.pod.ports as Port[];
    expect(ports.map((port) => port.target).sort()).toEqual([8081, 8333]);
    expect(ports.every((port) => port.host_ip === "127.0.0.1")).toBe(true);
  });
});

// HelixDB: the release local/README.md tells an upgrading install about is
// the one Compose runs, since its first start changes the volume for good.
describe.skipIf(!compose)("local/compose.yaml's HelixDB", () => {
  it("runs the release local/README.md names", () => {
    const image = composed({}).services.helix.image as string;
    const release =
      /^ghcr\.io\/helixdb\/helixdb:(v\d+\.\d+\.\d+)@sha256:[0-9a-f]{64}$/.exec(
        image,
      )?.[1];
    expect(release, image).toBeDefined();
    const readme = readFileSync("local/README.md", "utf8");
    expect(readme).toContain(`with HelixDB ${release}.`);
    expect(readme).toContain(`HelixDB ${release} moves the \`helix\` volume`);
  });
});

// The repository's root compose.yaml includes local/compose.yaml: the same
// project, services and volumes, so `docker compose up` from the root and
// from local/ run one install.
describe.skipIf(!compose)("the root compose.yaml", () => {
  it("is local/compose.yaml, as the same project", () => {
    const root = composed({}, ["compose.yaml"]) as ReturnType<
      typeof composed
    > & { name: string };
    const local = composed({}) as ReturnType<typeof composed> & {
      name: string;
    };
    expect(root.name).toBe("helix-foundry");
    expect(local.name).toBe("helix-foundry");
    expect(root.services).toEqual(local.services);
    expect(root.volumes).toEqual(local.volumes);
  });
});

// The ollama profile (Ollama in Docker): Ollama beside the agent on the
// pod's loopback, pinned by digest, and its one-shot model pull; the GPU
// file gives it the NVIDIA GPUs.
describe.skipIf(!compose)("local/compose.yaml's ollama profile", () => {
  // What setup.sh wrote for Ollama in Docker.
  const OLLAMA = {
    COMPOSE_PROFILES: "ollama",
    FOUNDRY_OLLAMA_MODEL: "qwen3.5:4b",
    FOUNDRY_OLLAMA_DIGEST: `sha256:${"ab".repeat(32)}`,
    FOUNDRY_AI_PROVIDER: "ollama",
    FOUNDRY_AI_BASE_URL: "http://127.0.0.1:11434",
    FOUNDRY_AI_MODEL: "qwen3.5:4b",
  };

  // Every image, Helix's releases and the others, is pinned by its tag and
  // digest: a tag alone could be pushed again under a running install.
  it("pins every service's image by tag and digest", () => {
    for (const [name, service] of Object.entries(composed(OLLAMA).services)) {
      expect(service.image, name).toMatch(
        /^(?:[^@\s]*\/)?[^/:@\s]+:[^/:@\s]+@sha256:[0-9a-f]{64}$/,
      );
    }
  });

  it("is off unless .env turns it on", () => {
    const services = Object.keys(composed({}).services);
    expect(services).not.toContain("ollama");
    expect(services).not.toContain("ollama-pull");
    expect(Object.keys(composed(OLLAMA).services)).toEqual(
      expect.arrayContaining(["ollama", "ollama-pull"]),
    );
  });

  it("runs Ollama on the agent's loopback, one model and call at a time", () => {
    const { services, volumes } = composed(OLLAMA);
    const ollama = services.ollama;
    expect(ollama.image).toMatch(/^ollama\/ollama:[\d.]+@sha256:[0-9a-f]{64}$/);
    expect(ollama.network_mode).toBe("service:pod");
    expect(services["ontology-agent"].network_mode).toBe("service:pod");
    expect(ollama.environment).toEqual({
      // The pod's loopback only (the image's own is 0.0.0.0): its API takes
      // no key, and the pod is on the project's network.
      OLLAMA_HOST: "127.0.0.1:11434",
      // Drafting's window, the card's default, so a call never reloads.
      OLLAMA_CONTEXT_LENGTH: "65536",
      OLLAMA_NUM_PARALLEL: "1",
      OLLAMA_MAX_LOADED_MODELS: "1",
      OLLAMA_KEEP_ALIVE: "10m",
      OLLAMA_NO_CLOUD: "1",
    });
    expect(ollama.volumes).toEqual([
      expect.objectContaining({
        type: "volume",
        source: "ollama",
        target: "/root/.ollama",
      }),
    ]);
    expect(volumes).toHaveProperty("ollama");
    expect(ollama.healthcheck.test).toEqual(["CMD", "ollama", "list"]);
    expect(ollama.oom_score_adj).toBe(500);
    // No published port: only what shares the pod's namespace reaches it.
    expect(ollama.ports).toBeUndefined();
    // The pod maps host.docker.internal for "Ollama on this computer".
    expect(services.pod.extra_hosts).toEqual([
      "host.docker.internal=host-gateway",
    ]);
  });

  it("pulls and checks .env's model once Ollama answers", () => {
    const pull = composed(OLLAMA).services["ollama-pull"];
    expect(pull.image).toBe(composed(OLLAMA).services.ollama.image);
    expect(pull.network_mode).toBe("service:pod");
    expect(pull.environment).toEqual({
      OLLAMA_HOST: "127.0.0.1:11434",
      MODEL: "qwen3.5:4b",
      DIGEST: `sha256:${"ab".repeat(32)}`,
    });
    expect(pull.depends_on.ollama.condition).toBe("service_healthy");
    expect(pull.restart).toBe("no");
    // Its default model is the install's.
    expect(
      composed({ COMPOSE_PROFILES: "ollama" }).services["ollama-pull"]
        .environment,
    ).toEqual({
      OLLAMA_HOST: "127.0.0.1:11434",
      MODEL: "qwen3.5:4b",
      DIGEST: "",
    });
  });

  it("makes it the install's AI as an .env names it", () => {
    expect(aiDefault(OLLAMA)).toEqual({
      ...NONE,
      PROVIDER: "ollama",
      BASE_URL: "http://127.0.0.1:11434",
      MODELS__DRAFT: "qwen3.5:4b",
      MODELS__ASK: "qwen3.5:4b",
      MODELS__EXTRACT: "qwen3.5:4b",
      MODELS__VERIFY: "qwen3.5:4b",
    });
  });

  it("loads models with the window the install's default asks for", () => {
    const wide = { ...OLLAMA, FOUNDRY_AI_CONTEXT_TOKENS: "131072" };
    expect(aiDefault(wide)).toMatchObject({ CONTEXT_TOKENS: "131072" });
    expect(composed(wide).services.ollama.environment).toMatchObject({
      OLLAMA_CONTEXT_LENGTH: "131072",
    });
  });

  it("gives it the NVIDIA GPUs with compose.gpu.yaml", () => {
    const files = ["local/compose.yaml", "local/compose.gpu.yaml"];
    expect(
      composed(OLLAMA, files).services.ollama.deploy.resources.reservations
        .devices,
    ).toEqual([{ driver: "nvidia", count: -1, capabilities: ["gpu"] }]);
    // And nothing more, without the profile.
    expect(Object.keys(composed({}, files).services)).not.toContain("ollama");
  });
});

// The release images local/compose.yaml pins, as local/README.md names
// them. That the pinned foundry and ontology agent speak one agent contract
// is checked against the images themselves: by CI's required check on every
// change to local/compose.yaml (.github/workflows/ci.yml), and by the Foundry
// image workflow's agent-contract job before every foundry release
// (.github/workflows/foundry-image.yml). Read from the file, so it needs no
// Docker.
describe("local/compose.yaml's release pins", () => {
  const file = readFileSync("local/compose.yaml", "utf8"),
    readme = readFileSync("local/README.md", "utf8");
  const tag = (image: string) =>
    file.match(
      new RegExp(`ghcr\\.io/helixdb/${image}:(\\d+\\.\\d+\\.\\d+)@`),
    )?.[1];

  it("are the images local/README.md names", () => {
    expect(readme).toContain(
      `\`foundry-site\` ${tag("foundry-site")}, \`foundry\` ${tag("foundry")} and \`ontology-agent\` ${tag("ontology-agent")}`,
    );
  });
});
