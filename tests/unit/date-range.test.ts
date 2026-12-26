import { describe, expect, it } from "vitest";
import {
  dayCount,
  dayOf,
  ordered,
  presetOf,
  presetRange,
  rangeSummary,
  rangeText,
  zoneText,
} from "@/web/kit/date-range";

const TODAY = "2026-12-21";
// Intl may space a range with thin or narrow spaces.
const plain = (s: string) => s.replace(/\s/g, " ");

describe("presets", () => {
  it("end today, each inclusive", () => {
    expect(presetRange("today", TODAY)).toEqual({ from: TODAY, to: TODAY });
    expect(presetRange("7", TODAY)).toEqual({ from: "2026-12-15", to: TODAY });
    expect(presetRange("30", TODAY)).toEqual({
      from: "2026-11-22",
      to: TODAY,
    });
    expect(presetRange("month", TODAY)).toEqual({
      from: "2026-12-01",
      to: TODAY,
    });
    expect(presetRange("any", TODAY)).toEqual({ from: "", to: "" });
  });
  it("count back across a month and a year", () => {
    expect(presetRange("7", "2027-01-03")).toEqual({
      from: "2026-12-28",
      to: "2027-01-03",
    });
  });
  it("stop at the first day there is", () => {
    expect(presetRange("30", TODAY, "2026-12-10")).toEqual({
      from: "2026-12-10",
      to: TODAY,
    });
    expect(presetRange("7", TODAY, "2026-11-01").from).toBe("2026-12-15");
  });
  it("read as pressed however the range was chosen, backwards too", () => {
    expect(presetOf({ from: "2026-12-15", to: TODAY }, TODAY)).toBe("7");
    expect(presetOf({ from: TODAY, to: "2026-12-15" }, TODAY)).toBe("7");
    expect(presetOf({ from: "", to: "" }, TODAY)).toBe("any");
    expect(presetOf({ from: "2026-12-14", to: TODAY }, TODAY)).toBeUndefined();
    // Clamped, Last 30 days is the range from the first day.
    expect(
      presetOf({ from: "2026-12-10", to: TODAY }, TODAY, "2026-12-10"),
    ).toBe("30");
  });
});

describe("days", () => {
  it("are the viewer's calendar days", () => {
    expect(dayOf(new Date(2026, 11, 21, 23, 59))).toBe("2026-12-21");
    expect(dayOf(new Date(2026, 0, 1, 0, 0))).toBe("2026-01-01");
  });
  it("count both ends, across a clock change and in order", () => {
    expect(dayCount({ from: "2026-12-01", to: "2026-12-14" })).toBe(14);
    expect(dayCount({ from: "2026-03-01", to: "2026-03-31" })).toBe(31);
    expect(dayCount({ from: "2026-11-30", to: "2026-12-01" })).toBe(2);
    expect(dayCount({ from: "2026-12-14", to: "2026-12-01" })).toBe(14);
    expect(dayCount({ from: "2026-12-01", to: "" })).toBeUndefined();
    expect(ordered({ from: "b", to: "a" })).toEqual({ from: "a", to: "b" });
  });
});

describe("words", () => {
  it("name the month once in a month, the year only when it isn't this one", () => {
    expect(
      plain(
        rangeText({ from: "2026-12-01", to: "2026-12-14" }, TODAY, "en-US"),
      ),
    ).toBe("Dec 1 – 14");
    expect(
      plain(
        rangeText({ from: "2025-12-21", to: "2026-01-08" }, TODAY, "en-US"),
      ),
    ).toBe("Dec 21, 2025 – Jan 8, 2026");
    expect(rangeText({ from: "2026-12-01", to: "" }, TODAY, "en-US")).toBe(
      "Since Dec 1",
    );
    expect(rangeText({ from: "", to: "2026-12-14" }, TODAY, "en-US")).toBe(
      "Until Dec 14",
    );
    expect(rangeText({ from: "", to: "" }, TODAY, "en-US")).toBe("Any time");
  });
  it("say the zone as its offset and place", () => {
    const winter = new Date("2026-12-21T12:00:00Z");
    expect(zoneText(winter, "America/New_York", "en-US")).toBe(
      "GMT−5 · New York",
    );
    expect(zoneText(winter, "UTC", "en-US")).toBe("GMT");
  });
  it("sum the range up: its days, its length, its zone", () => {
    expect(
      plain(
        rangeSummary(
          { from: "2026-12-01", to: "2026-12-14" },
          TODAY,
          "GMT−5 · New York",
          "en-US",
        ),
      ),
    ).toBe("Dec 1 – 14 · 14 days · your time, GMT−5 · New York");
    expect(
      rangeSummary({ from: TODAY, to: TODAY }, TODAY, "GMT", "en-US"),
    ).toBe("Dec 21 · 1 day · your time, GMT");
    expect(rangeSummary({ from: "", to: "" }, TODAY, "GMT", "en-US")).toBe(
      "Any time",
    );
  });
});
