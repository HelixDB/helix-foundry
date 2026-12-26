import { describe, expect, it } from "vitest";
import { formatDate, formatRelative, relativeChangesAt } from "@/web/kit/util";

const minute = 60_000,
  hour = 60 * minute,
  day = 24 * hour;
// Noon, local time, so a day either side stays a calendar day away.
const now = new Date(2026, 11, 7, 12).getTime();
const at = (ms: number) => new Date(now + ms).toISOString();
const rel = (ms: number) => formatRelative(at(ms), now);
const ahead = (ms: number) => formatRelative(at(ms), now, { future: true });

describe("formatDate", () => {
  it("names the year only when it isn't this one", () => {
    expect(formatDate("2026-03-04", false, { now })).not.toMatch(/2026/);
    expect(formatDate("2025-03-04", false, { now })).toMatch(/2025/);
    expect(formatDate("2026-03-04", false, { now, year: "always" })).toMatch(
      /2026/,
    );
  });

  it("writes the month as a word, never a numeric date", () => {
    expect(formatDate("2026-03-04", false, { now })).toMatch(/Mar/);
    expect(formatDate(at(0), true, { now })).not.toMatch(/\d+\/\d+/);
  });

  it("reads a plain day as that calendar day, with no time", () => {
    const text = formatDate("2026-03-04", true, { now, zone: true });
    expect(text).toMatch(/4/);
    expect(text).not.toMatch(/:|GMT|AM|PM/);
  });

  it("writes hours without a leading zero", () => {
    const text = formatDate(new Date(2026, 2, 4, 9, 5).toISOString(), true, {
      now,
    });
    expect(text).toMatch(/9:05/);
    expect(text).not.toMatch(/09:05/);
  });

  it("names the zone: the viewer's offset, or UTC", () => {
    expect(formatDate(at(0), true, { now, zone: true })).toMatch(/GMT|UTC/);
    expect(formatDate(at(0), true, { now, zone: true })).not.toMatch(/GMT-\d/);
    const utc = formatDate("2026-03-04T23:30:00Z", true, {
      now,
      zone: "UTC",
    });
    expect(utc).toMatch(/UTC/);
    expect(utc).toMatch(/11:30/);
    expect(utc).toMatch(/4/);
  });

  it("adds the weekday and seconds when asked", () => {
    const text = formatDate("2026-03-14T08:30:07Z", true, {
      now,
      zone: "UTC",
      weekday: true,
      seconds: true,
    });
    expect(text).toMatch(/Sat/);
    expect(text).toMatch(/8:30:07/);
  });

  it("shows the milliseconds when asked", () => {
    expect(
      formatDate("2026-03-14T08:30:07.123Z", true, {
        now,
        zone: "UTC",
        seconds: "ms",
      }),
    ).toMatch(/8:30:07\.123/);
  });

  it("shows a time in another zone, unnamed", () => {
    const text = formatDate("2026-12-22T14:00:00Z", true, {
      now,
      in: "America/New_York",
    });
    expect(text).toMatch(/9:00/);
    expect(text).not.toMatch(/GMT|UTC/);
    // The year is that zone's: New Year's Eve in New York is still 2026.
    expect(
      formatDate("2027-01-01T03:00:00Z", false, {
        now,
        in: "America/New_York",
      }),
    ).not.toMatch(/2027|2026/);
  });

  it("shows a month as its month and year, a year as itself, never a day", () => {
    // Read as UTC midnight, "2026-03" would be Feb 28 west of UTC.
    const month = formatDate("2026-03", true, { now, zone: true });
    expect(month).toMatch(/Mar/);
    expect(month).toMatch(/2026/);
    expect(month).not.toMatch(/\d{1,2},|:|GMT|AM|PM/);
    expect(formatDate("2026", true, { now })).toBe("2026");
    expect(formatDate("2025-12", false, { now })).toMatch(/Dec/);
  });

  it("gives back what it can't read", () => {
    expect(formatDate("not a date")).toBe("not a date");
  });
});

describe("formatRelative", () => {
  it("counts back whole minutes and hours, never ahead of an edge", () => {
    expect(rel(0)).toBe("just now");
    expect(rel(-59_999)).toBe("just now");
    expect(rel(-minute)).toBe("1m ago");
    expect(rel(-90 * minute)).toBe("1h ago");
    expect(rel(-(hour - 1))).toBe("59m ago");
    expect(rel(-(day - 1))).toBe("23h ago");
  });

  it("counts days as calendar days", () => {
    expect(rel(-day)).toBe("yesterday");
    expect(rel(-36 * hour)).toBe("yesterday");
    expect(rel(-3 * day)).toBe("3d ago");
    expect(rel(-6 * day)).toBe("6d ago");
    expect(rel(-7 * day)).toBe(formatDate(at(-7 * day), false, { now }));
  });

  it("says how far off a time meant to be ahead is", () => {
    expect(ahead(4_000)).toBe("in under a minute");
    expect(ahead(30_000)).toBe("in under a minute");
    expect(ahead(4.5 * minute)).toBe("in 4m");
    expect(ahead(3 * hour + minute)).toBe("in 3h");
    expect(ahead(day)).toBe("tomorrow");
    expect(ahead(5 * day)).toBe("in 5d");
    expect(ahead(30 * day)).toBe(formatDate(at(30 * day), false, { now }));
    expect(ahead(-5 * minute)).toBe("5m ago");
  });

  it("reads a past event ahead of the clock as just now (the server's clock)", () => {
    expect(rel(4_000)).toBe("just now");
    expect(rel(2 * minute)).toBe("just now");
    expect(rel(3 * hour)).toBe("just now");
  });

  it("is a few characters in compact form", () => {
    const short = (ms: number) =>
      formatRelative(at(ms), now, { compact: true });
    expect(short(0)).toBe("now");
    expect(short(5 * minute)).toBe("now");
    expect(short(-5 * minute)).toBe("5m");
    expect(short(-2 * hour)).toBe("2h");
    expect(short(-day)).toBe("1d");
    expect(short(-7 * day)).toBe("1w");
    expect(short(-28 * day)).toBe(formatDate(at(-28 * day), false, { now }));
  });

  it("is empty for no time", () => {
    expect(formatRelative("", now)).toBe("");
    expect(formatRelative("nope", now)).toBe("");
  });
});

describe("relativeChangesAt", () => {
  const changes = (ms: number) => relativeChangesAt(at(ms), now) - now;

  it("wakes at the next whole minute from the time under an hour", () => {
    expect(changes(-30_000)).toBe(30_000);
    expect(changes(-5 * minute - 10_000)).toBe(50_000);
  });

  it("wakes at the next whole hour from the time under a day", () => {
    expect(changes(-(2 * hour + 15 * minute))).toBe(45 * minute);
  });

  it("wakes at midnight for days", () => {
    const midnight = new Date(now);
    midnight.setHours(24, 0, 0, 0);
    expect(relativeChangesAt(at(-3 * day), now)).toBe(midnight.getTime());
  });

  it("wakes as a time ahead crosses each edge", () => {
    const ahead = (ms: number) =>
      relativeChangesAt(at(ms), now, { future: true }) - now;
    // In 4m 30s: "in 4m" until 4m are left.
    expect(ahead(4.5 * minute)).toBe(30_000);
    // 20s ahead: "in under a minute" until it's just now.
    expect(ahead(20_000)).toBe(20_000);
    // A past event ahead of the clock: just now until a minute after it.
    expect(changes(2 * minute)).toBe(3 * minute);
  });

  it("each wake changes the label (the timer fires just after the edge)", () => {
    for (const ms of [-30_000, -5 * minute, -3 * hour, 2 * minute]) {
      const next = relativeChangesAt(at(ms), now);
      expect(formatRelative(at(ms), next + 50)).not.toBe(rel(ms));
    }
    for (const ms of [20_000, 4.5 * minute, 2 * hour]) {
      const next = relativeChangesAt(at(ms), now, { future: true });
      expect(formatRelative(at(ms), next + 50, { future: true })).not.toBe(
        ahead(ms),
      );
    }
  });

  it("never wakes for no time", () => {
    expect(relativeChangesAt("nope", now)).toBe(Infinity);
  });
});
