import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type * as wfe from "@/shared/wfe";
import { limitGroups } from "@/web/areas/workspace/limits";
import {
  USAGE_WARNING,
  capBars,
  daysNote,
  usageDays,
  usageQuery,
  usageView,
} from "@/web/areas/workspace/usage";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { config, db, resetState } from "../../mock/state";

// Settings › Usage and Limits: the month's AI spend by task against each
// cap and by UTC day, and the fixed limits, read from the WFE's
// GetFoundryUsage, and the mock's route.

const entry = (
  task: wfe.FoundryUsageTask,
  spent: number,
  capMicros?: number,
  reserved = 0,
): wfe.FoundryUsageEntry => ({
  task,
  spentUsdMicros: String(spent),
  reservedUsdMicros: String(reserved),
  ...(capMicros === undefined ? {} : { capUsdMicros: String(capMicros) }),
});

describe("usageView", () => {
  it("shows every task's spend of its cap, API sources within loads", () => {
    expect(
      usageView({
        monthStart: "2026-10-01T00:00:00Z",
        resetsAt: "2026-11-01T00:00:00Z",
        totalUsdMicros: "17200000",
        tasks: [
          entry("FOUNDRY_USAGE_TASK_LOADS", 12_400_000, 50_000_000),
          entry("FOUNDRY_USAGE_TASK_API_SOURCES", 1_200_000, 20_000_000),
          entry("FOUNDRY_USAGE_TASK_QUESTIONS", 4_800_000, 15_000_000),
        ],
      }),
    ).toEqual({
      total: "$17.20",
      resets: "November 1",
      rows: [
        {
          task: "FOUNDRY_USAGE_TASK_LOADS",
          label: "Loads",
          hint: "Reading documents into your ontologies",
          within: false,
          spent: "$12.40",
          cap: { of: "of $50.00", fill: 0.248, level: "room" },
        },
        {
          task: "FOUNDRY_USAGE_TASK_API_SOURCES",
          label: "API sources",
          hint: "Part of Loads: reading API sources’ pieces no one asked for",
          within: true,
          spent: "$1.20",
          cap: { of: "of $20.00", fill: 0.06, level: "room" },
        },
        {
          task: "FOUNDRY_USAGE_TASK_QUESTIONS",
          label: "Questions",
          hint: "Answering questions about the data",
          within: false,
          spent: "$4.80",
          cap: { of: "of $15.00", fill: 0.32, level: "room" },
        },
      ],
    });
  });

  it("fills a question's bar with what running ones hold, and says how much", () => {
    const [row] = usageView({
      tasks: [
        entry("FOUNDRY_USAGE_TASK_QUESTIONS", 250_000, 15_000_000, 500_000),
      ],
    }).rows;
    expect(row).toMatchObject({
      spent: "$0.25",
      held: "$0.50",
      cap: { of: "of $15.00", fill: 0.05, level: "room" },
    });
  });

  it("warns from 80% of a cap and is full once spent, never past it", () => {
    const at = (spent: number, reserved = 0) =>
      usageView({
        tasks: [entry("FOUNDRY_USAGE_TASK_LOADS", spent, 10_000_000, reserved)],
      }).rows[0]!.cap;
    expect(USAGE_WARNING).toBe(0.8);
    expect(at(7_999_999)?.level).toBe("room");
    expect(at(8_000_000)).toEqual({
      of: "of $10.00",
      fill: 0.8,
      level: "warn",
    });
    expect(at(6_000_000, 2_000_000)?.level).toBe("warn");
    expect(at(10_000_000)).toEqual({ of: "of $10.00", fill: 1, level: "full" });
    expect(at(12_000_000)?.fill).toBe(1);
  });

  it("leaves the bar out for a task without a cap", () => {
    for (const capUsdMicros of [undefined, null, "0", "nope"]) {
      const [row] = usageView({
        tasks: [
          {
            task: "FOUNDRY_USAGE_TASK_LOADS",
            spentUsdMicros: "2000000",
            capUsdMicros,
          },
        ],
      }).rows;
      expect(row, String(capUsdMicros)).toEqual({
        task: "FOUNDRY_USAGE_TASK_LOADS",
        label: "Loads",
        hint: "Reading documents into your ontologies",
        within: false,
        spent: "$2.00",
      });
    }
  });

  it("reads an empty month, and fields at their defaults, as nothing spent", () => {
    const view = usageView({
      tasks: [
        { task: "FOUNDRY_USAGE_TASK_LOADS", capUsdMicros: "50000000" },
        { task: "FOUNDRY_USAGE_TASK_QUESTIONS", spentUsdMicros: "-5" },
      ],
    });
    expect(view.total).toBe("$0");
    expect(view.resets).toBe("");
    expect(view.rows.map((r) => [r.spent, r.cap?.fill, r.held])).toEqual([
      ["$0", 0, undefined],
      ["$0", undefined, undefined],
    ]);
  });

  it("keeps the WFE's tasks it knows, in its own order", () => {
    const view = usageView({
      resetsAt: "not a date",
      tasks: [
        entry("FOUNDRY_USAGE_TASK_QUESTIONS", 1, 15_000_000),
        entry("FOUNDRY_USAGE_TASK_UNSPECIFIED", 1, 1),
        entry("FOUNDRY_USAGE_TASK_DRAFTS" as wfe.FoundryUsageTask, 1, 1),
        entry("FOUNDRY_USAGE_TASK_LOADS", 1, 50_000_000),
      ],
    });
    expect(view.resets).toBe("");
    expect(view.rows.map((r) => r.label)).toEqual(["Loads", "Questions"]);
    expect(usageView({}).rows).toEqual([]);
  });

  it("shows every task with a dash and an empty bar until it is read", () => {
    const view = usageView(undefined);
    expect(view.total).toBe("—");
    expect(view.resets).toBe("");
    expect(
      view.rows.map((r) => [r.task, r.label, r.within, r.spent, r.cap]),
    ).toEqual(
      [
        ["FOUNDRY_USAGE_TASK_LOADS", "Loads", false],
        ["FOUNDRY_USAGE_TASK_API_SOURCES", "API sources", true],
        ["FOUNDRY_USAGE_TASK_QUESTIONS", "Questions", false],
        ["FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS", "Run assessments", false],
        ["FOUNDRY_USAGE_TASK_REVIEW_ADVICE", "Review suggestions", false],
      ].map((r) => [...r, "—", { of: "", fill: 0, level: "room" }]),
    );
  });
});

describe("usageDays", () => {
  const month = {
    monthStart: "2026-12-01T00:00:00Z",
    resetsAt: "2027-01-01T00:00:00Z",
  };
  const day = (
    d: string,
    task: wfe.FoundryUsageTask,
    micros: number | string,
  ) =>
    ({
      day: `2026-12-${d}T00:00:00Z`,
      task,
      spentUsdMicros: String(micros),
    }) as const;
  // The days of a month the WFE sent them for.
  const daysOf = (...args: Parameters<typeof usageDays>) => {
    const view = usageDays(...args);
    if (view.kind !== "days") throw new Error(`no days: ${view.kind}`);
    return view.days;
  };

  it("gives every day from the month's first through today, zeros filled, each task stacked", () => {
    const days = daysOf(
      {
        ...month,
        days: [
          day("01", "FOUNDRY_USAGE_TASK_LOADS", 2_000_000),
          day("01", "FOUNDRY_USAGE_TASK_QUESTIONS", 300_000),
          day("03", "FOUNDRY_USAGE_TASK_QUESTIONS", 120_000),
        ],
      },
      new Date("2026-12-04T23:59:59Z"),
    );
    expect(days).toEqual([
      {
        day: "2026-12-01",
        label: "Dec 1",
        loads: 2_000_000,
        questions: 300_000,
        total: 2_300_000,
      },
      { day: "2026-12-02", label: "Dec 2", loads: 0, questions: 0, total: 0 },
      {
        day: "2026-12-03",
        label: "Dec 3",
        loads: 0,
        questions: 120_000,
        total: 120_000,
      },
      { day: "2026-12-04", label: "Dec 4", loads: 0, questions: 0, total: 0 },
    ]);
  });

  it("stops at the month's last day once it is over, and reaches a day the WFE spent on past a lagging clock", () => {
    const over = daysOf(month, new Date("2027-02-10T00:00:00Z"));
    expect(over).toHaveLength(31);
    expect(over.at(-1)?.day).toBe("2026-12-31");
    const lagging = daysOf(
      { ...month, days: [day("05", "FOUNDRY_USAGE_TASK_LOADS", 1)] },
      new Date("2026-11-30T12:00:00Z"),
    );
    expect(lagging.map((d) => d.day)).toEqual([
      "2026-12-01",
      "2026-12-02",
      "2026-12-03",
      "2026-12-04",
      "2026-12-05",
    ]);
  });

  it("adds entries of one day, and leaves out other months, other tasks, bad days and negative spend", () => {
    const days = daysOf(
      {
        ...month,
        days: [
          day("02", "FOUNDRY_USAGE_TASK_LOADS", 1_000_000),
          day("02", "FOUNDRY_USAGE_TASK_LOADS", 500_000),
          day("02", "FOUNDRY_USAGE_TASK_QUESTIONS", -40),
          day("02", "FOUNDRY_USAGE_TASK_QUESTIONS", "nope"),
          day("02", "FOUNDRY_USAGE_TASK_REVIEW_ADVICE", 9),
          {
            day: "2026-11-30T00:00:00Z",
            task: "FOUNDRY_USAGE_TASK_LOADS",
            spentUsdMicros: "7",
          },
          {
            day: "2027-01-01T00:00:00Z",
            task: "FOUNDRY_USAGE_TASK_LOADS",
            spentUsdMicros: "7",
          },
          {
            day: "never",
            task: "FOUNDRY_USAGE_TASK_LOADS",
            spentUsdMicros: "7",
          },
          { task: "FOUNDRY_USAGE_TASK_LOADS", spentUsdMicros: "7" },
        ],
      },
      new Date("2026-12-02T08:00:00Z"),
    );
    expect(days.map((d) => [d.day, d.loads, d.questions])).toEqual([
      ["2026-12-01", 0, 0],
      ["2026-12-02", 1_500_000, 0],
    ]);
  });

  it("is pending until the month is read, and reads a month without its reset as 31 days", () => {
    expect(usageDays(undefined)).toEqual({ kind: "pending" });
    expect(usageDays({})).toEqual({ kind: "pending" });
    expect(usageDays({ monthStart: "garbage" })).toEqual({ kind: "pending" });
    const noReset = daysOf(
      { monthStart: "2026-12-01T00:00:00Z" },
      new Date("2027-03-01T00:00:00Z"),
    );
    expect(noReset[0]?.day).toBe("2026-12-01");
    expect(noReset).toHaveLength(31);
    // A clock before the month still shows its first day.
    expect(
      daysOf(month, new Date("2026-11-01T00:00:00Z")).map((d) => d.day),
    ).toEqual(["2026-12-01"]);
  });

  it("says the days weren't sent when loads or questions spent without them, and zeros a month that spent nothing", () => {
    const at = new Date("2026-12-02T08:00:00Z");
    // A WFE before FoundryUsage.days: the month spent, no day says so.
    for (const task of [
      "FOUNDRY_USAGE_TASK_LOADS",
      "FOUNDRY_USAGE_TASK_QUESTIONS",
    ] as const)
      for (const days of [undefined, []])
        expect(
          usageDays({ ...month, tasks: [entry(task, 12_400_000)], days }, at),
        ).toEqual({ kind: "unsent" });
    // Spend the chart doesn't stack, or none at all, is days of zeros
    // (grpc-gateway leaves an empty list out).
    for (const tasks of [
      [entry("FOUNDRY_USAGE_TASK_REVIEW_ADVICE", 250_000)],
      [
        entry("FOUNDRY_USAGE_TASK_LOADS", 0),
        entry("FOUNDRY_USAGE_TASK_QUESTIONS", 0),
      ],
      undefined,
    ])
      expect(
        daysOf({ ...month, ...(tasks ? { tasks } : {}) }, at).map(
          (d) => d.total,
        ),
      ).toEqual([0, 0]);
    // Days sent: drawn, whatever the tasks say.
    expect(
      daysOf(
        {
          ...month,
          tasks: [entry("FOUNDRY_USAGE_TASK_LOADS", 12_400_000)],
          days: [day("02", "FOUNDRY_USAGE_TASK_LOADS", 12_400_000)],
        },
        at,
      ).map((d) => d.loads),
    ).toEqual([0, 12_400_000]);
  });
});

describe("capBars", () => {
  it("draws each capped task's spend and holds as percents of its cap, in Usage's order", () => {
    expect(
      capBars({
        tasks: [
          entry("FOUNDRY_USAGE_TASK_QUESTIONS", 3_000_000, 15_000_000, 600_000),
          entry("FOUNDRY_USAGE_TASK_LOADS", 12_500_000, 50_000_000),
        ],
      }),
    ).toEqual([
      {
        task: "FOUNDRY_USAGE_TASK_LOADS",
        label: "Loads",
        within: false,
        spent: 12_500_000,
        held: 0,
        cap: 50_000_000,
        spentPct: 25,
        heldPct: 0,
        level: "room",
        value: "$12.50 of $50.00",
        status: "25% used",
      },
      {
        task: "FOUNDRY_USAGE_TASK_QUESTIONS",
        label: "Questions",
        within: false,
        spent: 3_000_000,
        held: 600_000,
        cap: 15_000_000,
        spentPct: 20,
        heldPct: 4,
        level: "room",
        value: "$3.00 of $15.00",
        status: "24% used",
      },
    ]);
  });

  it("warns from 80%, says a full cap in words, and never draws past it", () => {
    const at = (spent: number, held = 0) =>
      capBars({
        tasks: [entry("FOUNDRY_USAGE_TASK_LOADS", spent, 10_000_000, held)],
      })[0]!;
    expect(at(8_000_000)).toMatchObject({ level: "warn", status: "80% used" });
    expect(at(7_000_000, 3_500_000)).toMatchObject({
      spentPct: 70,
      heldPct: 30,
      level: "full",
      status: "Cap reached",
    });
    expect(at(14_000_000, 1)).toMatchObject({
      spentPct: 100,
      heldPct: 0,
      level: "full",
    });
  });

  it("leaves out a task without a cap, one it doesn't know, and everything before the month is read", () => {
    expect(
      capBars({
        tasks: [
          { task: "FOUNDRY_USAGE_TASK_LOADS", spentUsdMicros: "1" },
          entry("FOUNDRY_USAGE_TASK_QUESTIONS", 1, 0),
          entry("FOUNDRY_USAGE_TASK_UNSPECIFIED", 1, 1),
          entry("FOUNDRY_USAGE_TASK_API_SOURCES", -5, 20_000_000),
        ],
      }).map((b) => [b.task, b.within, b.spent]),
    ).toEqual([["FOUNDRY_USAGE_TASK_API_SOURCES", true, 0]]);
    expect(capBars(undefined)).toEqual([]);
  });
});

describe("daysNote", () => {
  it("names the tasks counted by month only that spent, with what they spent", () => {
    expect(
      daysNote({
        tasks: [
          entry("FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS", 300_000),
          entry("FOUNDRY_USAGE_TASK_REVIEW_ADVICE", 250_000),
          entry("FOUNDRY_USAGE_TASK_API_SOURCES", 900_000),
          entry("FOUNDRY_USAGE_TASK_LOADS", 900_000),
        ],
      }),
    ).toBe(
      "Run assessments ($0.30) and Review suggestions ($0.25) count by month only, so they aren’t in the days. API sources’ spend is part of Loads’.",
    );
    expect(
      daysNote({ tasks: [entry("FOUNDRY_USAGE_TASK_REVIEW_ADVICE", 250_000)] }),
    ).toBe(
      "Review suggestions ($0.25) counts by month only, so it isn’t in the days. API sources’ spend is part of Loads’.",
    );
    for (const usage of [
      undefined,
      {},
      { tasks: [entry("FOUNDRY_USAGE_TASK_REVIEW_ADVICE", 0)] },
    ])
      expect(daysNote(usage)).toBe("API sources’ spend is part of Loads’.");
  });
});

describe("limitGroups", () => {
  const limits: wfe.FoundryLimits = {
    loadMaxUsdMicros: "20000000",
    questionMaxUsdMicros: "500000",
    granteeQuestionsMonthlyUsdMicros: "10000000",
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
  const outline = (groups: ReturnType<typeof limitGroups>) =>
    groups.map((g) => [g.label, g.rows.map((r) => [r.label, r.value])]);

  it("groups the monthly caps and every fixed limit, in order", () => {
    expect(
      outline(
        limitGroups(limits, {
          tasks: [
            entry("FOUNDRY_USAGE_TASK_LOADS", 0, 50_000_000),
            entry("FOUNDRY_USAGE_TASK_API_SOURCES", 0, 20_000_000),
            entry("FOUNDRY_USAGE_TASK_QUESTIONS", 0, 15_000_000),
            entry("FOUNDRY_USAGE_TASK_REVIEW_ADVICE", 0),
          ],
        }),
      ),
    ).toEqual([
      [
        "Spending",
        [
          ["Loads each month", "$50.00"],
          ["API sources each month", "$20.00"],
          ["Questions each month", "$15.00"],
          ["One load", "$20.00"],
          ["One question", "$0.50"],
          ["A restricted member’s questions each month", "$10.00"],
        ],
      ],
      [
        "Documents",
        [
          ["Uploaded documents", "200"],
          ["Document sets", "20"],
          ["A text document", "1 MB"],
          ["A table file", "3 MB"],
          ["A PDF", "3 MB"],
          ["Documents a connection keeps per set", "1,000"],
        ],
      ],
      [
        "Data",
        [
          ["Rows in a synced table", "2,000,000"],
          ["A synced table", "2 GB"],
          ["Syncs running at once", "3"],
          ["API sources", "20"],
          ["Send tokens per API source", "10"],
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
  });

  it("says API sources' cap is part of Loads', and a PDF's pages", () => {
    const groups = limitGroups(limits, {
      tasks: [entry("FOUNDRY_USAGE_TASK_API_SOURCES", 0, 20_000_000)],
    });
    expect(groups[0]!.rows[0]!.hint).toBe("Part of Loads’ cap");
    expect(groups[1]!.rows.find((r) => r.label === "A PDF")?.hint).toBe(
      "At most 150 pages: a longer one isn’t read",
    );
  });

  it("reads a draft's tables at zero as no limit, and fields the WFE left out as zero", () => {
    const groups = limitGroups({}, {});
    expect(
      groups
        .find((g) => g.label === "Ontologies")
        ?.rows.find((r) => r.label === "Tables a draft reads")?.value,
    ).toBe("No limit");
    expect(groups[0]!.rows.map((r) => r.value)).toEqual(["$0", "$0", "$0"]);
    expect(groups[1]!.rows.map((r) => r.value)).toEqual([
      "0",
      "0",
      "0 B",
      "0 B",
      "0 B",
      "0",
    ]);
  });

  it("shows a dash for every value until they are read, each cap included", () => {
    const groups = limitGroups(undefined, undefined);
    expect(groups.map((g) => g.label)).toEqual([
      "Spending",
      "Documents",
      "Data",
      "Ontologies",
      "Analyst",
    ]);
    expect(groups[0]!.rows.map((r) => r.label).slice(0, 5)).toEqual([
      "Loads each month",
      "API sources each month",
      "Questions each month",
      "Run assessments each month",
      "Review suggestions each month",
    ]);
    expect(new Set(groups.flatMap((g) => g.rows.map((r) => r.value)))).toEqual(
      new Set(["—"]),
    );
    // The limits without the month: the caps wait, the rest show.
    const noMonth = limitGroups(limits, undefined);
    expect(noMonth[0]!.rows[0]).toEqual({
      label: "Loads each month",
      value: "—",
    });
    expect(noMonth[4]!.rows[0]!.value).toBe("30");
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
              ? { usage: { totalUsdMicros: "5" }, limits: { documentSets: 20 } }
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

  it("reads the workspace's month, briefly cached", async () => {
    const q = usageQuery("ws 1");
    expect(q.queryKey).toEqual(["ws 1", "foundry-usage"]);
    expect(q.staleTime).toBe(15_000);
    expect(await q.queryFn()).toEqual({
      usage: { totalUsdMicros: "5" },
      limits: { documentSets: 20 },
    });
    expect(calls[0]).toBe("/papi/v1/workspaces/ws%201/foundry/usage");
    // An answer without either reads as an empty month and no limits.
    expect(await q.queryFn()).toEqual({ usage: {} });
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

  it("serves the month with every task's cap, the total counting loads, questions and assessments", async () => {
    (config as { askSpentUsdMicros?: number }).askSpentUsdMicros = 2_500_000;
    const r = await call("GET", "/v1/workspaces/ws_acme/foundry/usage");
    expect(r.status).toBe(200);
    const u = r.body.usage as wfe.FoundryUsage;
    expect(u.monthStart).toBe("2026-10-01T00:00:00.000Z");
    expect(u.resetsAt).toBe("2026-11-01T00:00:00.000Z");
    expect(u.tasks?.map((t) => [t.task, t.capUsdMicros])).toEqual([
      ["FOUNDRY_USAGE_TASK_LOADS", "100000000"],
      ["FOUNDRY_USAGE_TASK_API_SOURCES", "20000000"],
      ["FOUNDRY_USAGE_TASK_QUESTIONS", "30000000"],
      ["FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS", "20000000"],
      ["FOUNDRY_USAGE_TASK_REVIEW_ADVICE", "10000000"],
    ]);
    const spent = Object.fromEntries(
      u.tasks!.map((t) => [t.task, Number(t.spentUsdMicros)]),
    );
    expect(spent.FOUNDRY_USAGE_TASK_QUESTIONS).toBeGreaterThanOrEqual(
      2_500_000,
    );
    expect(Number(u.totalUsdMicros)).toBe(
      spent.FOUNDRY_USAGE_TASK_LOADS! +
        spent.FOUNDRY_USAGE_TASK_QUESTIONS! +
        spent.FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS!,
    );
  });

  it("serves loads' and questions' days that add up to their month, and the backend's default limits", async () => {
    (config as { askSpentUsdMicros?: number }).askSpentUsdMicros = 2_500_000;
    const r = await call("GET", "/v1/workspaces/ws_acme/foundry/usage");
    const u = r.body.usage as wfe.FoundryUsage;
    const spentOf = (task: wfe.FoundryUsageTask) =>
      Number(u.tasks!.find((t) => t.task === task)!.spentUsdMicros);
    const daysOf = (task: wfe.FoundryUsageTask) =>
      (u.days || [])
        .filter((d) => d.task === task)
        .reduce((n, d) => n + Number(d.spentUsdMicros), 0);
    expect(daysOf("FOUNDRY_USAGE_TASK_LOADS")).toBe(
      spentOf("FOUNDRY_USAGE_TASK_LOADS"),
    );
    expect(daysOf("FOUNDRY_USAGE_TASK_QUESTIONS")).toBe(
      spentOf("FOUNDRY_USAGE_TASK_QUESTIONS"),
    );
    // What the month spent before falls on its first day.
    expect(u.days).toContainEqual({
      day: "2026-10-01T00:00:00Z",
      task: "FOUNDRY_USAGE_TASK_QUESTIONS",
      spentUsdMicros: "2500000",
    });
    expect(r.body.limits).toMatchObject({
      loadMaxUsdMicros: "20000000",
      uploadedDocuments: 200,
      documentSets: 20,
      questionsPerHour: 30,
    });
  });

  it("with usageHistory, gives each day before today some spend, in the month's totals too", async () => {
    (config as { usageHistory?: boolean }).usageHistory = true;
    const r = await call("GET", "/v1/workspaces/ws_acme/foundry/usage");
    const u = r.body.usage as wfe.FoundryUsage;
    const days = u.days || [];
    // Oldest first, loads before questions on a day, none of today's or later.
    expect(days.map((d) => d.day)).toEqual([...days.map((d) => d.day)].sort());
    expect(
      new Set(
        days
          .filter((d) => d.task === "FOUNDRY_USAGE_TASK_QUESTIONS")
          .map((d) => d.day!.slice(0, 10)),
      ).size,
    ).toBeGreaterThanOrEqual(24);
    expect(days.every((d) => Number(d.spentUsdMicros) > 0)).toBe(true);
    const sum = days.reduce((n, d) => n + Number(d.spentUsdMicros), 0);
    expect(Number(u.totalUsdMicros)).toBe(
      sum +
        Number(
          u.tasks!.find(
            (t) => t.task === "FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS",
          )!.spentUsdMicros,
        ),
    );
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
