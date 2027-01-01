import { readFileSync } from "node:fs";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type * as wfe from "@/shared/wfe";
import {
  UPLOAD_COUNTS_MS,
  heldCounts,
  limitSections,
  type LimitSection,
} from "@/web/areas/workspace/limits";
import {
  aiUsage,
  saysAiUsed,
  stoppedByAllowance,
  tooLittleLeft,
  usageQuery,
  usedUpText,
  workOf,
} from "@/web/areas/workspace/usage";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { db, resetState } from "../../mock/state";

// Settings › Usage and Limits: how much of its plan's AI a workspace has
// used and the fixed limits, read from the WFE's GetFoundryUsage, and the
// mock's route.

describe("aiUsage", () => {
  const ai = (a: wfe.FoundryAIAllowance = {}): wfe.FoundryAIAllowance => ({
    usedPermille: 620,
    resetsAt: "2027-01-14T23:30:00Z",
    period: "FOUNDRY_AI_PERIOD_BILLING",
    shares: [
      { work: "FOUNDRY_AI_WORK_LOADS", usedPermille: 616 },
      { work: "FOUNDRY_AI_WORK_DRAFTS", usedPermille: 4 },
    ],
    ...a,
  });

  it("says the percent used, the UTC day it resets and each kind of work's part", () => {
    expect(aiUsage(ai())).toEqual({
      title: "AI usage",
      until: "Resets 14 January",
      fill: 0.62,
      used: "62%",
      usedUp: false,
      ownKey: false,
      shares: [
        {
          work: "FOUNDRY_AI_WORK_LOADS",
          label: "Loads",
          hint: "Reading documents into your ontologies",
          used: "62%",
        },
        {
          work: "FOUNDRY_AI_WORK_DRAFTS",
          label: "Drafts",
          hint: "Writing and changing ontologies",
          used: "under 1%",
        },
      ],
    });
  });

  it("says 100% only once it is all used, and never nothing of something", () => {
    for (const [usedPermille, used] of [
      [undefined, "0%"],
      [0, "0%"],
      [1, "under 1%"],
      [9, "under 1%"],
      [10, "1%"],
      [15, "2%"],
      [994, "99%"],
      [999, "99%"],
      [1000, "100%"],
      // A WFE that sent more than the whole, or less than none.
      [1340, "100%"],
      [-3, "0%"],
    ] as const)
      expect(aiUsage(ai({ usedPermille })).used, `${usedPermille}`).toBe(used);
    expect(aiUsage(ai({ usedPermille: 1340 })).fill).toBe(1);
    // Whether it is used up is the WFE's word, as its refusals'.
    expect(aiUsage(ai({ usedPermille: 1000 })).usedUp).toBe(false);
    expect(aiUsage(ai({ usedUp: true })).usedUp).toBe(true);
  });

  it("says when a trial ends, which its plan knows", () => {
    const trial = ai({
      period: "FOUNDRY_AI_PERIOD_TRIAL",
      resetsAt: undefined,
    });
    expect(aiUsage(trial, new Date("2027-01-14T09:00:00Z"))).toMatchObject({
      title: "AI used in your trial",
      until: "Trial ends 14 January",
    });
    // The plan isn't read yet.
    expect(aiUsage(trial)).toMatchObject({
      title: "AI used in your trial",
      until: "",
    });
  });

  it("says no day when nothing says it starts over", () => {
    for (const resetsAt of [undefined, null, "", "soon"])
      expect(aiUsage(ai({ resetsAt })).until).toBe("");
  });

  it("reads an empty answer, work it doesn't know, and a part under a thousandth", () => {
    expect(aiUsage({})).toEqual({
      title: "AI usage",
      until: "",
      fill: 0,
      used: "0%",
      usedUp: false,
      ownKey: false,
      shares: [],
    });
    expect(
      aiUsage(
        ai({
          shares: [
            { work: "FOUNDRY_AI_WORK_CHECKS" },
            {
              work: "FOUNDRY_AI_WORK_X" as wfe.FoundryAIWork,
              usedPermille: 50,
            },
            { usedPermille: 20 },
          ],
        }),
      ).shares.map((s) => [s.work, s.label, s.used]),
    ).toEqual([
      ["FOUNDRY_AI_WORK_CHECKS", "Checks", "under 1%"],
      ["FOUNDRY_AI_WORK_UNSPECIFIED", "Other work", "5%"],
      ["FOUNDRY_AI_WORK_UNSPECIFIED", "Other work", "2%"],
    ]);
  });
});

describe("the parts of what is used", () => {
  it("add up to the percent the bar says", () => {
    const used = (...parts: number[]) =>
      aiUsage({
        usedPermille: parts.reduce((n, p) => n + p, 0),
        shares: parts.map((usedPermille) => ({
          work: "FOUNDRY_AI_WORK_LOADS",
          usedPermille,
        })),
      });
    expect(used(335, 335, 330).shares.map((s) => s.used)).toEqual([
      "34%",
      "33%",
      "33%",
    ]);
    for (const parts of [
      [335, 335, 330],
      [206, 206, 206],
      [455, 255, 155, 85, 45],
      [333, 333, 333],
    ]) {
      const { shares, used: whole } = used(...parts);
      expect(
        shares.reduce((n, s) => n + parseInt(s.used, 10), 0),
        `${parts}`,
      ).toBe(parseInt(whole, 10));
    }
  });
});

describe("saysAiUsed", () => {
  it("is so once it decides, or can't be read", () => {
    expect(saysAiUsed()).toBe(false);
    expect(saysAiUsed({ limits: {}, ai: null })).toBe(false);
    expect(saysAiUsed({ ai: {} })).toBe(true);
    expect(saysAiUsed({ aiUnread: true })).toBe(true);
  });
});

describe("stoppedByAllowance", () => {
  // Work that stopped has no sign of why but its words: the backend's are
  // read from its source, so a change there fails here.
  const words = readFileSync("backend/workspace/allowance/words.go", "utf8"),
    constant = (name: string) => {
      const said = words.match(new RegExp(`\\b${name}\\s*=\\s*"([^"]+)"`))?.[1];
      expect(said, name).toBeTruthy();
      return said!;
    };
  it("knows the backend's own words, and nothing else's", () => {
    for (const name of ["usedForPeriod", "usedInTrial"])
      expect(
        stoppedByAllowance(constant(name) + constant("haveStopped")),
        name,
      ).toBe(true);
    const little = constant("TooLittleWords");
    expect(stoppedByAllowance(little)).toBe(true);
    expect(tooLittleLeft(little)).toBe(true);
    expect(tooLittleLeft(constant("usedForPeriod"))).toBe(false);
    for (const other of [
      undefined,
      null,
      "",
      constant("HeldWords"),
      "The load reached its spending cap.",
      "Questions are paused here until 14 January.",
    ])
      expect(stoppedByAllowance(other), `${other}`).toBe(false);
  });
});

describe("usedUpText", () => {
  const ai = { usedUp: true, resetsAt: "2027-01-14T23:30:00Z" },
    stopped =
      "This workspace has used its AI for this period, so questions, Founder, loads, drafts and agents have stopped.",
    day = new Date("2027-02-01T00:00:00Z"),
    paid = { periodEnd: day, next: null };

  it("says what each role can do on each plan", () => {
    for (const [plan, owner, admin, member] of [
      [
        { state: "renewing", tier: "pro", ...paid },
        "To go on now, upgrade to Max or add your own model key.",
        "To go on now, upgrade to Max or ask an owner to add a model key.",
        "An owner can upgrade to Max or add a model key.",
      ],
      [
        { state: "ending", tier: "max", ...paid },
        "To go on now, add your own model key.",
        "To go on now, ask an owner to add a model key.",
        "An owner can add a model key.",
      ],
      // Free, and before a trial starts: a key needs a plan that is sold.
      ...(
        [
          { state: "free" },
          { state: "scheduled", startsAt: day, endsAt: day },
        ] as const
      ).map(
        (plan) =>
          [
            plan,
            "To go on now, upgrade to Pro.",
            "To go on now, upgrade to Pro.",
            "An owner can upgrade to Pro.",
          ] as const,
      ),
    ] as const)
      for (const [role, can] of [
        ["owner", owner],
        ["admin", admin],
        ["member", member],
      ] as const)
        expect(usedUpText(ai, plan, role), `${plan.state} ${role}`).toBe(
          `${stopped} It resets on 14 January. ${can}`,
        );
  });

  it("says a trial's is gone, which never starts over", () => {
    const trial = { state: "trial", endsAt: day } as const;
    expect(usedUpText(ai, trial, "owner")).toBe(
      "This workspace has used the AI in its trial, so questions, Founder, loads, drafts and agents have stopped. To go on now, add a card or add your own model key.",
    );
    expect(usedUpText(ai, trial, "member")).toBe(
      "This workspace has used the AI in its trial, so questions, Founder, loads, drafts and agents have stopped. An owner can add a card or add a model key.",
    );
  });

  it("names no day it wasn't given", () => {
    for (const resetsAt of [undefined, null, "", "soon"])
      expect(usedUpText({ ...ai, resetsAt }, { state: "free" }, "owner")).toBe(
        `${stopped} To go on now, upgrade to Pro.`,
      );
  });
});

describe("workOf", () => {
  it("names the work each route that may be refused starts", () => {
    const W = "/v1/workspaces/w/foundry",
      O = `${W}/ontologies/o`;
    expect(
      [
        `${O}/questions`,
        `${W}/agent/turns`,
        `${W}/company-research`,
        `${W}/company-research/r:draft-goal`,
        `${O}/loads`,
        `${O}/loads/l:continue`,
        `${W}/documents/d:deep-read`,
        `${O}:generate`,
        `${O}/plans:propose`,
        `${O}/plans/p:continue`,
        `${O}/generations/g:answer`,
      ].map(workOf),
    ).toEqual([
      "questions",
      "founder",
      "founder",
      "founder",
      "loads",
      "loads",
      "loads",
      "drafts",
      "drafts",
      "drafts",
      "drafts",
    ]);
  });
});

describe("limitSections", () => {
  const limits: wfe.FoundryLimits = {
    textDocumentMaxBytes: String(1 << 20),
    tableDocumentMaxBytes: String(3 << 20),
    pdfDocumentMaxBytes: String(3 << 20),
    pdfMaxPages: 150,
    uploadedDocuments: 200,
    documentSets: 20,
    connectorSetDocuments: 1000,
    syncedTableMaxRows: "2000000",
    syncedTableMaxBytes: String(2 * 1024 ** 3),
    syncsRunning: 3,
    apiSources: 20,
    apiSourceTokens: 10,
    generationTables: 200,
    generationsPerHour: 10,
    loadsKept: 5,
    questionsPerHour: 30,
    questionsRunning: 2,
    granteeQuestionsPerHour: 10,
  };
  const outline = (sections: LimitSection[]) =>
    sections.map((s) => [s.label, s.rows.map((r) => [r.label, r.limit])]);
  const row = (v: LimitSection[], key: string) =>
    v.flatMap((s) => s.rows).find((r) => r.key === key);

  it("puts what the workspace holds against its limits in their sections, and says the fullest on each", () => {
    const v = limitSections(limits, {
      uploadedDocuments: 37,
      documentSets: 17,
      apiSources: 20,
    });
    expect(
      ["uploadedDocuments", "documentSets", "apiSources"].map((k) => {
        const r = row(v, k)!;
        return [r.limit, r.use?.used, r.use?.level, r.use?.said];
      }),
    ).toEqual([
      ["200", "37", "room", "37 of 200, 19% used"],
      ["20", "17", "warn", "17 of 20, 85% used"],
      ["20", "20", "full", "20 of 20, Limit reached"],
    ]);
    expect(v.map((s) => [s.label, s.level])).toEqual([
      ["Documents", "warn"],
      ["Synced data", "full"],
      ["Ontologies", "room"],
      ["Analyst", "room"],
    ]);
    // Full outranks warn in one section.
    expect(
      limitSections(limits, { uploadedDocuments: 170, documentSets: 20 })[0]!
        .level,
    ).toBe("full");
    // A workspace past a limit (legacy sets) fills the bar, no further.
    expect(
      row(limitSections(limits, { documentSets: 24 }), "documentSets")!.use,
    ).toMatchObject({ used: "24", fill: 1, level: "full" });
  });

  it("shows a count not read yet as a dash, one that couldn't be read in words, and no use until the limits are read", () => {
    expect(row(limitSections(limits, {}), "uploadedDocuments")).toMatchObject({
      limit: "200",
      use: { used: "—", fill: 0, said: "Up to 200; counting" },
    });
    expect(
      row(limitSections(limits, { apiSources: null }), "apiSources")!.use,
    ).toEqual({
      used: "Couldn’t count",
      fill: 0,
      level: "room",
      said: "Up to 20; how many there are couldn’t be read",
    });
    const none = row(
      limitSections(undefined, { uploadedDocuments: 3 }),
      "uploadedDocuments",
    )!;
    expect(none.limit).toBe("—");
    expect(none.use).toBeUndefined();
    // A limit of zero has no room: anything counted fills it.
    expect(
      row(limitSections({ apiSources: 0 }, { apiSources: 1 }), "apiSources"),
    ).toMatchObject({ limit: "0", use: { fill: 1, level: "full" } });
    expect(
      row(limitSections({}, { apiSources: 0 }), "apiSources")!.use,
    ).toMatchObject({ fill: 1, level: "full", said: "0 of 0, Limit reached" });
  });

  it("sections every fixed limit, in order, each by its key", () => {
    const v = limitSections(limits, {});
    expect(outline(v)).toEqual([
      [
        "Documents",
        [
          ["Uploaded documents", "200"],
          ["Document sets", "20"],
          ["A text document", "1 MB"],
          ["A table file", "3 MB"],
          ["A PDF", "3 MB"],
          ["Pages read of a PDF", "150"],
          ["Documents a connection keeps per set", "1,000"],
        ],
      ],
      [
        "Synced data",
        [
          ["API sources", "20"],
          ["API keys per API source", "10"],
          ["Rows in a synced table", "2,000,000"],
          ["A synced table", "2 GB"],
          ["Syncs running at once", "3"],
        ],
      ],
      [
        "Ontologies",
        [
          ["Tables a draft reads", "200"],
          ["Drafts started an hour", "10"],
          ["Loads kept per ontology", "5"],
        ],
      ],
      [
        "Analyst",
        [
          ["Questions asked an hour", "30"],
          ["Questions running at once", "2"],
          ["A restricted member’s questions an hour", "10"],
        ],
      ],
    ]);
    // Every FoundryLimits field shows once, by its key.
    const keys = v.flatMap((s) => s.rows.map((r) => r.key));
    expect(new Set(keys).size).toBe(keys.length);
    expect(new Set(keys)).toEqual(new Set(Object.keys(limits)));
    // Only what the workspace holds has a use.
    expect(
      v.flatMap((s) => s.rows.filter((r) => r.use).map((r) => r.key)),
    ).toEqual(["uploadedDocuments", "documentSets", "apiSources"]);
  });

  it("reads a draft's tables at zero as no limit, and fields the WFE left out as zero", () => {
    const v = limitSections({}, {});
    expect(row(v, "generationTables")!.limit).toBe("No limit");
    expect(v[0]!.rows.map((r) => r.limit)).toEqual([
      "0",
      "0",
      "0 B",
      "0 B",
      "0 B",
      "0",
      "0",
    ]);
  });

  it("shows a dash for every fixed limit until they are read", () => {
    const v = limitSections(undefined, {});
    expect(new Set(v.flatMap((s) => s.rows.map((r) => r.limit)))).toEqual(
      new Set(["—"]),
    );
    expect(v.every((s) => s.level === "room")).toBe(true);
  });
});

describe("heldCounts", () => {
  const now = new Date("2026-12-16T12:00:00Z");

  it("counts uploads as the backend's cap does, the sets people made, and the API sources", () => {
    expect(
      heldCounts(
        [
          { id: "d1", status: "uploaded" },
          { id: "d2", status: "uploaded", setId: "s1" },
          // Waiting for its bytes: it holds a place for 15 minutes.
          {
            id: "d3",
            status: "pending_upload",
            createdAt: "2026-12-16T11:46:00Z",
          },
          // Abandoned: no longer counts.
          {
            id: "d4",
            status: "pending_upload",
            createdAt: "2026-12-16T11:44:00Z",
          },
          { id: "d5", status: "pending_upload" },
          { id: "d6", status: "deleted" },
        ],
        [
          { id: "s1", documents: 3 },
          { id: "s2" },
          { id: "s3", documents: 9, connector: { connectorId: "c1" } },
          { id: "s4", documents: 4, connector: null },
        ],
        [
          { id: "c1", kind: "granola" },
          { id: "c2", kind: "events" },
          { id: "c3", kind: "events" },
          // A Clay source counts toward the API sources' cap.
          { id: "c4", kind: "clay" },
        ],
        now,
      ),
    ).toEqual({ uploadedDocuments: 3, documentSets: 3, apiSources: 3 });
  });

  it("keeps each list's count unset until it is read, and null when it couldn't be", () => {
    expect(heldCounts(undefined, undefined, undefined, now)).toEqual({
      uploadedDocuments: undefined,
      documentSets: undefined,
      apiSources: undefined,
    });
    expect(heldCounts([], null, [], now)).toEqual({
      uploadedDocuments: 0,
      documentSets: null,
      apiSources: 0,
    });
    // An upload's place lasts UPLOAD_COUNTS_MS, to the millisecond.
    const at = (ms: number) => [
      {
        id: "d",
        status: "pending_upload" as const,
        createdAt: new Date(now.getTime() - ms).toISOString(),
      },
    ];
    expect(
      heldCounts(at(UPLOAD_COUNTS_MS), [], [], now).uploadedDocuments,
    ).toBe(1);
    expect(
      heldCounts(at(UPLOAD_COUNTS_MS + 1), [], [], now).uploadedDocuments,
    ).toBe(0);
  });
});

describe("usageQuery", () => {
  const calls: string[] = [];
  beforeEach(() => {
    calls.length = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        calls.push(url);
        return new Response(
          JSON.stringify(
            calls.length === 1
              ? { ai: { usedPermille: 5 }, limits: { documentSets: 20 } }
              : {},
          ),
          { status: 200, headers: { "content-type": "application/json" } },
        );
      }),
    );
    vi.stubGlobal("window", {
      location: { pathname: "/", search: "", hash: "", assign: () => {} },
    });
  });
  afterEach(() => vi.unstubAllGlobals());

  it("reads how much the workspace has used and its limits, briefly cached", async () => {
    const q = usageQuery("ws 1");
    expect(q.queryKey).toEqual(["ws 1", "foundry-usage"]);
    expect(q.staleTime).toBe(15_000);
    expect(await q.queryFn()).toEqual({
      ai: { usedPermille: 5 },
      limits: { documentSets: 20 },
    });
    expect(calls[0]).toBe("/papi/v1/workspaces/ws%201/foundry/usage");
  });
});

describe("the mock's usage route", () => {
  const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
  async function call(
    method: HttpMethod,
    path: string,
    userId = "usr_ada",
  ): Promise<MockReply & { body: any }> {
    const url = new URL(path, "http://mock");
    for (const r of compiled) {
      const params = r.method === method && matchTemplate(r.c, url.pathname);
      if (!params) continue;
      return (await r.handle({
        method,
        path: url.pathname,
        params,
        query: url.searchParams,
        body: undefined,
        principal: { user: db.users.get(userId)!, sessionId: "s" },
      })) as MockReply & { body: any };
    }
    throw new Error(`no mock route for ${method} ${path}`);
  }
  beforeEach(() => {
    vi.useFakeTimers({ now: new Date("2026-10-25T12:00:00Z") });
    resetState();
  });
  afterEach(() => {
    vi.useRealTimers();
    resetState();
  });

  it("serves how much is used and the backend's default limits, and no amount", async () => {
    const r = await call("GET", "/v1/workspaces/ws_acme/foundry/usage");
    expect(r.status).toBe(200);
    expect(r.body.ai).toMatchObject({
      usedPermille: 0,
      period: "FOUNDRY_AI_PERIOD_BILLING",
    });
    expect(r.body.limits).toMatchObject({
      uploadedDocuments: 2000,
      documentSets: 20,
      questionsPerHour: 200,
    });
    expect(JSON.stringify(r.body)).not.toMatch(/usd/i);
  });

  it("refuses someone outside the workspace", async () => {
    db.users.set("usr_eve", {
      id: "usr_eve",
      workosId: "user_01EVE",
      email: "eve@example.com",
      firstName: "Eve",
      lastName: "",
      createdAt: "2026-10-01T09:00:00.000Z",
    });
    const r = await call(
      "GET",
      "/v1/workspaces/ws_acme/foundry/usage",
      "usr_eve",
    );
    expect(r.status).toBe(403);
  });
});
