import { describe, expect, it } from "vitest";
import {
  MAX_CAP_USD,
  MUTABLE,
  aiSwitch,
  capInput,
  parseCap,
  spendLine,
  toggleMuted,
} from "../../src/web/areas/decisions/settings-model";

describe("the monthly cap", () => {
  it("reads dollars as millionths", () => {
    expect(parseCap("20")).toEqual({ ok: true, micros: 20e6 });
    expect(parseCap(" $12.50 ")).toEqual({ ok: true, micros: 12.5e6 });
    expect(parseCap("1,200")).toEqual({ ok: true, micros: 1200e6 });
    expect(parseCap("0")).toEqual({ ok: true, micros: 0 });
    expect(parseCap("0.07")).toEqual({ ok: true, micros: 70000 });
  });
  it("refuses what is not dollars or is a typo", () => {
    for (const bad of ["", "lots", "-5", "1.234", "$", "5e3"])
      expect(parseCap(bad)).toEqual({
        ok: false,
        error: "Enter dollars, like 20 or 12.50.",
      });
    expect(parseCap(String(MAX_CAP_USD + 1))).toEqual({
      ok: false,
      error: "The most is $100,000 a month.",
    });
    expect(parseCap(String(MAX_CAP_USD)).ok).toBe(true);
  });
  it("shows a cap as typed", () => {
    expect(capInput(20e6)).toBe("20");
    expect(capInput(12.5e6)).toBe("12.5");
  });
  it("says the month's spend and how full the cap is", () => {
    expect(
      spendLine({ spentUsdMicros: 2e6, effectiveMonthlyUsdMicros: 10e6 }),
    ).toEqual({ text: "$2.00 of $10.00 spent this month", fill: 0.2 });
    expect(
      spendLine({ spentUsdMicros: 12e6, effectiveMonthlyUsdMicros: 10e6 }).fill,
    ).toBe(1);
    expect(
      spendLine({ spentUsdMicros: 0, effectiveMonthlyUsdMicros: 0 }),
    ).toEqual({ text: "$0 of $0 spent this month", fill: 1 });
  });
});

describe("the AI switch and muted families", () => {
  it("is open when the build's provider can run it", () => {
    expect(
      aiSwitch({ agentAvailable: true, agentUnavailableReason: "" }),
    ).toEqual({ disabled: false, note: null });
  });
  it("is shut with the backend's reason, and says the rest still appears", () => {
    expect(
      aiSwitch({
        agentAvailable: false,
        agentUnavailableReason: "Ollama takes one call at a time.",
      }),
    ).toEqual({
      disabled: true,
      note: "Ollama takes one call at a time. Insights, changes and leads still appear.",
    });
    expect(
      aiSwitch({ agentAvailable: false, agentUnavailableReason: "No provider" })
        .note,
    ).toBe("No provider. Insights, changes and leads still appear.");
    expect(
      aiSwitch({ agentAvailable: false, agentUnavailableReason: " " }).note,
    ).toBe("Insights, changes and leads still appear.");
  });
  it("toggles a family and leaves out the ones a goal turns on", () => {
    expect(toggleMuted([], "mix")).toEqual(["mix"]);
    expect(toggleMuted(["mix", "hub"], "mix")).toEqual(["hub"]);
    expect(MUTABLE).not.toContain("hunt");
    expect(MUTABLE).not.toContain("goal_progress");
  });
});
