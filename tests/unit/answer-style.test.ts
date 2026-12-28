import { readFileSync } from "node:fs";
import { join } from "node:path";
import { beforeEach, describe, expect, it } from "vitest";
import {
  MAX_INSTRUCTION,
  answerLength,
  canonicalLanguage,
  languageName,
  styleRefusal,
  trimInstruction,
} from "@/shared/answer-style";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { db, resetState } from "../../mock/state";

// A workspace's answer style (src/shared/answer-style.ts) is checked in the
// backend's words (backend/store/model: NewAnswerStyle), and the mock serves
// the setting as the backend does (backend/server/api/answer_settings.go).

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<MockReply & { body: any }> {
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, path);
    if (!params) continue;
    return (await r.handle({
      method,
      path,
      params,
      query: new URLSearchParams(),
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no mock route for ${method} ${path}`);
}
const S = "/v1/workspaces/ws_acme/foundry/answer-settings";
const style = (over: object = {}) => ({
  language: "",
  length: "FOUNDRY_ANSWER_LENGTH_STANDARD",
  instruction: "",
  compactWidgets: false,
  ...over,
});

describe("an answer style", () => {
  it("canonicalises a known language's tag, and refuses anything else", () => {
    expect(canonicalLanguage(" pt-br ")).toBe("pt-BR");
    expect(canonicalLanguage("FR")).toBe("fr");
    expect(canonicalLanguage("zh-hant")).toBe("zh-Hant");
    expect(canonicalLanguage("")).toBe("");
    expect(canonicalLanguage("  ")).toBe("");
    for (const bad of [
      "french",
      "xx",
      "und",
      "en US",
      "en_US",
      "e",
      "fr-",
      "a".repeat(36),
      "fr-CA-" + "x".repeat(30),
    ])
      expect(canonicalLanguage(bad), bad).toBeUndefined();
  });

  // The backend's test reads the same cases (backend/store/model
  // TestAnswerLanguagesShared), so the two checks can't drift apart unseen.
  // `site` stands in for `canonical` where the browser's ICU reads a tag
  // apart from the backend's library.
  it("reads every shared language case as the backend's test does", () => {
    const { cases } = JSON.parse(
      readFileSync(
        join(
          __dirname,
          "../../backend/store/model/testdata/answer-languages.json",
        ),
        "utf8",
      ),
    ) as {
      cases: {
        tag: string;
        canonical?: string | null;
        site?: string | null;
      }[];
    };
    expect(cases.length).toBeGreaterThan(0);
    for (const c of cases) {
      const want = "site" in c ? c.site : c.canonical;
      expect(canonicalLanguage(c.tag) ?? null, JSON.stringify(c.tag)).toBe(
        want,
      );
    }
  });

  it("says why the backend would refuse it, in its words", () => {
    expect(styleRefusal("fr", "Lead with the figure.")).toBeUndefined();
    expect(styleRefusal("", "")).toBeUndefined();
    expect(styleRefusal("xx", "")).toBe(
      'invalid answer style: language "xx" is not a BCP 47 tag of a known language, such as fr or pt-BR',
    );
    expect(styleRefusal("", "é".repeat(MAX_INSTRUCTION))).toBeUndefined();
    // Characters, not UTF-16 units: an emoji is one.
    expect(styleRefusal("", "😀".repeat(MAX_INSTRUCTION))).toBeUndefined();
    expect(styleRefusal("", "a".repeat(MAX_INSTRUCTION + 1))).toBe(
      "invalid answer style: the instruction is 301 characters, at most 300",
    );
    for (const note of [
      "One.\nTwo.",
      "a\tb",
      "a\u2028b",
      "a\u2029b",
      "a\u0085b",
      "a\u007fb",
    ])
      expect(styleRefusal("", note), JSON.stringify(note)).toBe(
        "invalid answer style: the instruction is one line, without control characters",
      );
    // What the backend trims first never counts.
    expect(
      styleRefusal("", `\n\t ${"a".repeat(MAX_INSTRUCTION)} \ufeff\n`),
    ).toBeUndefined();
  });

  it("trims a note as the backend stores it", () => {
    expect(trimInstruction("\ufeff  Lead with the figure.\n\u0085")).toBe(
      "Lead with the figure.",
    );
    expect(trimInstruction("a  b")).toBe("a  b");
  });

  it("reads a length the API answers, standard for anything else", () => {
    expect(answerLength("FOUNDRY_ANSWER_LENGTH_SHORT")).toBe(
      "FOUNDRY_ANSWER_LENGTH_SHORT",
    );
    expect(answerLength("FOUNDRY_ANSWER_LENGTH_DETAILED")).toBe(
      "FOUNDRY_ANSWER_LENGTH_DETAILED",
    );
    for (const l of [
      undefined,
      "",
      "FOUNDRY_ANSWER_LENGTH_UNSPECIFIED",
      "brief",
    ])
      expect(answerLength(l)).toBe("FOUNDRY_ANSWER_LENGTH_STANDARD");
  });

  it("names a language in English, else by its tag", () => {
    expect(languageName("pt-BR")).toBe("Brazilian Portuguese");
    expect(languageName("fr")).toBe("French");
    expect(languageName("xx")).toBe("xx");
    expect(languageName("not a tag")).toBe("not a tag");
  });
});

describe("the mock's answer settings", () => {
  beforeEach(() => resetState());

  it("reads the defaults until an owner or admin saves the whole setting", async () => {
    expect((await call("GET", S)).body.settings).toEqual({
      ...style(),
      canChange: true,
      updatedByUserId: "",
      updatedAt: null,
    });
    const saved = await call(
      "PATCH",
      S,
      style({
        language: "pt-br",
        length: "FOUNDRY_ANSWER_LENGTH_SHORT",
        instruction: "  Lead with the figure.\n",
        compactWidgets: true,
      }),
    );
    expect(saved.status).toBe(200);
    expect(saved.body.settings).toMatchObject({
      language: "pt-BR",
      length: "FOUNDRY_ANSWER_LENGTH_SHORT",
      instruction: "Lead with the figure.",
      compactWidgets: true,
      canChange: true,
      updatedByUserId: "usr_ada",
    });
    expect(saved.body.settings.updatedAt).toBeTruthy();
    // UNSPECIFIED is standard, and the rest is written whole.
    const again = await call("PATCH", S, {
      length: "FOUNDRY_ANSWER_LENGTH_UNSPECIFIED",
    });
    expect(again.body.settings).toMatchObject(style());
    // Another workspace's setting is its own; a reset forgets them.
    await call("PATCH", S, style({ language: "fr" }));
    resetState();
    expect((await call("GET", S)).body.settings.language).toBe("");
  });

  it("lets a member and a restricted member read it, never change it", async () => {
    await call("PATCH", S, style({ language: "fr" }));
    for (const user of ["usr_alan", "usr_eve"]) {
      const read = await call("GET", S, undefined, user);
      expect(read.status, user).toBe(200);
      expect(read.body.settings).toMatchObject({
        language: "fr",
        canChange: false,
      });
      const write = await call("PATCH", S, style(), user);
      expect(write.status, user).toBe(403);
    }
    expect((await call("PATCH", S, style(), "usr_alan")).body.message).toBe(
      "only the workspace's owners and admins change how its answers read",
    );
    expect((await call("GET", S)).body.settings.language).toBe("fr");
  });

  it("refuses what the backend refuses, in its words", async () => {
    const refused = async (body: object) => {
      const r = await call("PATCH", S, body);
      expect(r.status).toBe(400);
      return r.body.message as string;
    };
    expect(await refused(style({ length: "brief" }))).toBe(
      "length brief is none Foundry knows",
    );
    expect(await refused(style({ language: "klingon" }))).toContain(
      'language "klingon" is not a BCP 47 tag',
    );
    expect(await refused(style({ instruction: "a\nb" }))).toBe(
      "invalid answer style: the instruction is one line, without control characters",
    );
    expect((await call("GET", S)).body.settings.updatedAt).toBeNull();
  });
});
