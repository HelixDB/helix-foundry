import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import type * as wfe from "@/shared/wfe";

// An install pays its own model provider, so its pages say what AI work cost
// in dollars (SHOWS_COST in src/shared/deployment.ts). The hosted site's words
// for the same are each model's own tests: none of them names an amount.

let ask: typeof import("@/web/areas/ontology/ask-model"),
  documents: typeof import("@/web/areas/documents/model"),
  progress: typeof import("@/web/areas/ontology/progress"),
  plan: typeof import("@/web/areas/ontology/plan-model"),
  lanes: typeof import("@/web/areas/ontology/plan-edit"),
  links: typeof import("@/web/areas/suggestions/add-link");

beforeAll(async () => {
  vi.stubEnv("NEXT_PUBLIC_FOUNDRY_MODE", "local");
  vi.resetModules();
  ask = await import("@/web/areas/ontology/ask-model");
  documents = await import("@/web/areas/documents/model");
  progress = await import("@/web/areas/ontology/progress");
  plan = await import("@/web/areas/ontology/plan-model");
  lanes = await import("@/web/areas/ontology/plan-edit");
  links = await import("@/web/areas/suggestions/add-link");
});
afterAll(() => {
  vi.unstubAllEnvs();
  vi.resetModules();
});

describe("what AI work cost, on an install", () => {
  it("names the amount a question stopped at", () => {
    const budget = {
      questionUsdMicros: "750000",
      maxSteps: 12,
      maxWallSecs: 180,
    };
    // The engine stops at spend once what is left can't pay for another
    // step, so it never says the whole cap was spent. No month binds an
    // unmetered one, but a question's own cap may stop it.
    for (const unmetered of [false, true])
      expect(ask.budgetStop("spend", { ...budget, unmetered }).text).toBe(
        "What was left of the $0.75 a question may spend couldn’t pay for another step before it could answer. Ask something narrower.",
      );
    expect(ask.budgetStop(undefined, budget).text).toBe(
      "It used what a question may ($0.75, 12 steps or 3 minutes) before it could answer. Ask something narrower.",
    );
  });

  it("quotes a deep read, and what is left of a month that has a budget", () => {
    const quote = {
      available: true,
      pages: 3,
      model: "claude-haiku-5-5",
      estimateUsdMicros: "6000",
      maxUsdMicros: "30000",
    };
    const text = (left: Partial<wfe.FoundryDeepReadQuote>) =>
      documents.deepReadOffer({ ...quote, ...left }, true);
    const reads =
      "claude-haiku-5-5 reads its 3 pages as pictures. Usually under $0.01, at most $0.03";
    expect(text({ unmetered: true })).toMatchObject({ text: `${reads}.` });
    expect(text({ monthLeftUsdMicros: "10000000" })).toMatchObject({
      text: `${reads}; this month has $10.00 left for reading PDFs with AI.`,
    });
    // The WFE leaves a 0 out.
    for (const left of [{ monthLeftUsdMicros: "0" }, {}])
      expect(text(left)).toMatchObject({
        text: `${reads}; this month has $0 left for reading PDFs with AI.`,
      });
    expect(
      documents.deepReadOffer(
        {
          unavailable: "FOUNDRY_DEEP_READ_UNAVAILABLE_BUDGET",
          monthLeftUsdMicros: "20000",
          maxUsdMicros: "30000",
        },
        true,
      ),
    ).toEqual({
      kind: "refused",
      settings: false,
      text: "This month’s budget for reading PDFs with AI has $0.02 left, and this one may cost up to $0.03. It starts again on the 1st.",
    });
  });

  it("counts a draft's spend against its cap, where there is one", () => {
    const spend = (p: wfe.OntologyGenerationProgress) =>
      progress.agentStats(p).find((s) => s.label === "Spend")?.value;
    expect(spend({ usd: 1.2, maxUsd: 10 })).toBe("$1.20 of $10.00");
    expect(spend({ maxUsd: 10 })).toBe("$0.00 of $10.00");
    // A continue still queued carries no caps (the store knows none).
    expect(spend({ usd: 0 })).toBe("$0.00");
  });

  it("says what a plan of subgraphs costs, has spent and stopped at", () => {
    const estimate = {
      usdMicros: "3750000",
      secs: "675",
      entries: [{ units: 9 }, { units: 6 }],
      samples: 0,
      measured: false,
    };
    expect(plan.estimateLine(estimate)).toBe(
      "About $3.75 and 11 minutes for 2 subgraphs of 15 sources, at default rates until this workspace has 3 drafts to measure.",
    );
    // Whole drafts' rates, their spend scaled, until 3 subgraph drafts.
    expect(plan.estimateLine({ ...estimate, samples: 3 })).toBe(
      "About $3.75 and 11 minutes for 2 subgraphs of 15 sources, at this workspace’s rates from its last 3 drafts, with spend scaled up for drafting one subgraph at a time until 3 subgraph drafts measure it.",
    );
    const lane = {
      entry: 0,
      name: "core",
      mode: "draft",
      state: "drafted",
      usdMicros: 1_200_000,
      elapsedSecs: 420,
      steps: 1,
    } as Parameters<typeof lanes.laneLine>[0];
    expect(lanes.laneLine(lane)).toBe("Drafted · $1.20 · 7 min");
    expect(lanes.laneLine({ ...lane, usdMicros: 0 })).toBe("Drafted · 7 min");
    expect(
      plan.holdCopy({
        id: "p1",
        state: "holding",
        holdReason: "ceiling",
        maxUsdMicros: "2000000",
        spentUsdMicros: "2100000",
        steps: [],
      })?.text,
    ).toBe("Reached the $2.00 ceiling. A run may pass it by up to one step.");
    expect(plan.HOLD_ACTION_WORDS.raise).toBe("Raise and continue");
  });

  it("says what filling a link has spent, and nothing on a model without a price", () => {
    const text = (cap: number) =>
      links.stateText({
        kind: "applying",
        version: 8,
        owed: 2,
        done: 1,
        left: 0,
        resolved: 3,
        refused: 0,
        facts: 2,
        spent: 0.0125,
        cap,
        pausedUntil: undefined,
        stopReason: "",
      });
    expect(text(5)).toBe(
      "Filling the current load (version 8) with this link: 1 of 2 documents, $0.01 of $5.00.",
    );
    expect(text(0)).toBe(
      "Filling the current load (version 8) with this link: 1 of 2 documents.",
    );
  });
});
