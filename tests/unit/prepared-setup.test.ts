import { afterEach, describe, expect, it, vi } from "vitest";
import { readPreparedSetup, setupsOrigin } from "@/server/prepared-setup";
import {
  SETUP_TOKEN,
  goalQuestions,
  parsePreparedSetup,
} from "@/shared/prepared-setup";
import { parseReturnPath } from "@/shared/return-path";
import { maskPath } from "@/shared/usage";
import { MAX_GOAL_DATA } from "@/web/areas/ontology/goal-prompt";
import {
  answersKey,
  asResearched,
  isPrepared,
  preparedGoalData,
  savedFrom,
} from "@/web/areas/ontology/prepared-model";
import {
  keepNewOntology,
  readNewOntology,
} from "@/web/areas/ontology/new-ontology";
import { catalogEntry, isOfEntry } from "@/web/areas/data/model";
import { MOCK_SETUP, MOCK_SETUP_TOKEN } from "../../mock/prepared-setups";

// Setups Helix prepared for a company: their file, where the site reads it
// and what the new-ontology wizard makes of it.

const { v: _, ...SETUP } = MOCK_SETUP;

describe("parsePreparedSetup", () => {
  it("reads a whole setup, trimmed, without fields it doesn't know", () => {
    expect(
      parsePreparedSetup({ ...MOCK_SETUP, name: " Globex operations ", x: 1 }),
    ).toEqual(SETUP);
  });
  it.each([
    ["no object", null],
    ["another version", { ...MOCK_SETUP, v: 2 }],
    ["a missing field", { ...MOCK_SETUP, goal: undefined }],
    ["a blank field", { ...MOCK_SETUP, lead: "  " }],
    ["a field that isn't text", { ...MOCK_SETUP, summary: 4 }],
    ["a goal over its limit", { ...MOCK_SETUP, goal: "a".repeat(2001) }],
    ["questions that aren't a list", { ...MOCK_SETUP, questions: {} }],
    [
      "a question without a guess",
      { ...MOCK_SETUP, questions: [{ question: "Who?" }] },
    ],
    [
      "too many questions",
      { ...MOCK_SETUP, questions: Array(6).fill(MOCK_SETUP.questions[0]) },
    ],
    ["a source that isn't an object", { ...MOCK_SETUP, sources: ["stripe"] }],
    [
      "a kind that isn't a slug",
      { ...MOCK_SETUP, sources: [{ kind: "../x", for: "Orders" }] },
    ],
    [
      "a source that doesn't say what for",
      { ...MOCK_SETUP, sources: [{ kind: "stripe", for: "" }] },
    ],
  ])("takes none of one with %s", (_, value) => {
    expect(parsePreparedSetup(value)).toBeUndefined();
  });
  it("counts characters, not UTF-16 units", () => {
    expect(
      parsePreparedSetup({ ...MOCK_SETUP, name: "🙂".repeat(100) }),
    ).toBeDefined();
  });
});

describe("SETUP_TOKEN", () => {
  it.each([
    [MOCK_SETUP_TOKEN, true],
    ["a-b-c1-abcdefghij234567klmn", true],
    ["abcdefghij234567klmn", false],
    ["globex-abcdefghij234567klm", false],
    ["globex-abcdefghij234567klm1", false],
    ["Globex-abcdefghij234567klmn", false],
    ["../globex-abcdefghij234567klmn", false],
    [`${"a".repeat(70)}-abcdefghij234567klmn`, false],
  ])("%s: %s", (token, ok) => {
    expect(SETUP_TOKEN.test(token)).toBe(ok);
  });
});

it("goalQuestions are the goal's lines that ask, without list markers", () => {
  expect(
    goalQuestions("Ops use it.\n- Which are late?\n2. Who pays?\n* Why?\nNo."),
  ).toEqual(["Which are late?", "Who pays?", "Why?"]);
});

describe("setupsOrigin", () => {
  it.each([
    ["Helix's assets", {}, false, "https://assets.helix-db.com"],
    [
      "the mock's",
      { FOUNDRY_SETUPS_ORIGIN: "http://127.0.0.1:4110" },
      false,
      "http://127.0.0.1:4110",
    ],
    ["none self-hosted", {}, true, null],
    [
      "none over plain http",
      { FOUNDRY_SETUPS_ORIGIN: "http://example.com" },
      false,
      null,
    ],
    [
      "none with a path",
      { FOUNDRY_SETUPS_ORIGIN: "https://example.com/x" },
      false,
      null,
    ],
    [
      "none for what isn't an address",
      { FOUNDRY_SETUPS_ORIGIN: "x" },
      false,
      null,
    ],
  ])("%s", (_, env, selfHosted, origin) => {
    expect(setupsOrigin(env, selfHosted)).toBe(origin);
  });
});

describe("readPreparedSetup", () => {
  afterEach(() => vi.unstubAllGlobals());
  const answer = (res: () => Response | Promise<Response>) => {
    const fetch = vi.fn(async () => res());
    vi.stubGlobal("fetch", fetch);
    return fetch;
  };
  const read = () => readPreparedSetup(MOCK_SETUP_TOKEN, "https://cdn.example");

  it("reads the token's file", async () => {
    const fetch = answer(() => Response.json(MOCK_SETUP));
    expect(await read()).toEqual({ kind: "found", setup: SETUP });
    expect(fetch).toHaveBeenCalledWith(
      `https://cdn.example/docs/foundry/setups/${MOCK_SETUP_TOKEN}.json`,
      expect.objectContaining({ redirect: "error" }),
    );
  });
  it.each([403, 404])("%i is no setup", async (status) => {
    answer(() => new Response("", { status }));
    expect(await read()).toEqual({ kind: "missing" });
  });
  it.each([
    ["the CDN failing", () => new Response("", { status: 500 })],
    ["a file that isn't JSON", () => new Response("<html>")],
    ["a file that doesn't read", () => Response.json({ v: 1 })],
    ["no answer", () => Promise.reject(new TypeError("fetch failed"))],
  ])("fails on %s", async (_, res) => {
    answer(res);
    expect(await read()).toEqual({ kind: "failed" });
  });
  it("asks nothing for what isn't a token, or without an origin", async () => {
    const fetch = answer(() => Response.json(MOCK_SETUP));
    expect(await readPreparedSetup("../x", "https://cdn.example")).toEqual({
      kind: "missing",
    });
    expect(await readPreparedSetup(MOCK_SETUP_TOKEN, null)).toEqual({
      kind: "missing",
    });
    expect(fetch).not.toHaveBeenCalled();
  });
});

it("a link survives sign-in, its data isn't a page, and analytics mask its token", () => {
  const link = `/ontology/new?setup=${MOCK_SETUP_TOKEN}&utm_source=outreach`;
  expect(parseReturnPath(link)).toBe(link);
  expect(parseReturnPath(`/setups/${MOCK_SETUP_TOKEN}`)).toBeNull();
  expect(maskPath(`/for/${MOCK_SETUP_TOKEN}`)).toBe("/for/*");
});

describe("the wizard's choices", () => {
  const saved = savedFrom(MOCK_SETUP_TOKEN, SETUP, "t1");
  const store = new Map<string, string>();
  afterEach(() => {
    store.clear();
    vi.unstubAllGlobals();
  });

  it("are the setup's, and are read back as they were kept", () => {
    vi.stubGlobal("sessionStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
    });
    keepNewOntology("ws1", saved);
    const read = readNewOntology("ws1")!;
    expect(read).toEqual(saved);
    expect(read).toMatchObject({
      domain: "globex.example",
      goal: SETUP.goal,
      drafted: { goal: SETUP.goal, name: "Globex operations" },
      token: "t1",
      startWith: SETUP.sources,
    });
    expect(read.company!.answers).toEqual([
      ["q1", SETUP.questions[0]!.bestGuess],
      ["q2", SETUP.questions[1]!.bestGuess],
    ]);
    expect(isPrepared(read.company!.research)).toBe(true);
    expect(isPrepared({ id: "res1" })).toBe(false);
    // What to connect first is dropped where it doesn't read.
    store.set(
      "foundry.new-ontology.v1:ws1",
      JSON.stringify({ ...saved, startWith: [{ kind: "stripe" }, 1] }),
    );
    expect(readNewOntology("ws1")!.startWith).toEqual([]);
  });

  it("tell an answer changed since the goal was written", () => {
    const company = asResearched(saved.company!.research),
      changed = {
        ...company,
        answers: new Map(company.answers).set("q2", "A week after"),
      };
    expect(
      answersKey({
        ...company,
        answers: new Map(saved.company!.answers),
      }),
    ).toBe(answersKey(company));
    expect(answersKey(changed)).not.toBe(answersKey(company));
    expect(answersKey({ ...company, summary: "Pumps." })).not.toBe(
      answersKey(company),
    );
  });

  it("send what was answered with the chosen data, within its limit", () => {
    const company = asResearched(saved.company!.research);
    const blank = { ...company, answers: new Map([["q1", " "]]) };
    expect(preparedGoalData(company, "Shop: orders")).toBe(
      `What the company answered:\n- ${SETUP.questions[0]!.question}\n  ${SETUP.questions[0]!.bestGuess}\n- ${SETUP.questions[1]!.question}\n  ${SETUP.questions[1]!.bestGuess}\n\nShop: orders`,
    );
    expect(preparedGoalData(blank, "Shop: orders")).toBe("Shop: orders");
    expect(preparedGoalData(blank, "")).toBe("");
    expect(preparedGoalData(company, "a".repeat(20_000))).toHaveLength(
      MAX_GOAL_DATA,
    );
  });
});

it("the mock's setup names kinds the catalog has", () => {
  for (const { kind } of SETUP.sources)
    expect(kind === "documents" || !!catalogEntry(kind)).toBe(true);
});

it("a connection is its catalog entry's by its host or by reading Teams, as well as its kind", () => {
  const mysql = {
      kind: "mysql",
      config: { mysql: { host: "db.abc.eu-west-1.rds.amazonaws.com" } },
    } as Parameters<typeof isOfEntry>[1],
    teams = (on: boolean) =>
      ({
        kind: "microsoft365",
        config: { microsoft365: { teams: on } },
      }) as Parameters<typeof isOfEntry>[1];
  expect(isOfEntry(catalogEntry("rds")!, mysql)).toBe(true);
  expect(isOfEntry(catalogEntry("supabase")!, mysql)).toBe(false);
  expect(isOfEntry(catalogEntry("mysql")!, mysql)).toBe(true);
  expect(isOfEntry(catalogEntry("teams")!, teams(true))).toBe(true);
  expect(isOfEntry(catalogEntry("teams")!, teams(false))).toBe(false);
  expect(isOfEntry(catalogEntry("microsoft365")!, teams(false))).toBe(true);
});
