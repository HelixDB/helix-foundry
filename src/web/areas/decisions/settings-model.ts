import { formatUsd } from "../documents/model";
import type { Family, Settings } from "./model";

// Settings › Decisions (settings.tsx): the monthly cap a person types, the
// month's spend, the AI switch's note and the muted families. Pure.

/** The most a cap may be set to, in dollars: a typo guard. */
export const MAX_CAP_USD = 100_000;

/**
 * A monthly cap typed in dollars ("12", "$12.50", "1,200") as millionths of
 * a dollar, or what is wrong with it.
 *
 * @example
 * parseCap("$12.50"); // { ok: true, micros: 12500000 }
 * parseCap("lots"); // { ok: false, error: "Enter dollars, like 20 or 12.50." }
 */
export function parseCap(
  input: string,
): { ok: true; micros: number } | { ok: false; error: string } {
  const t = input.trim().replace(/^\$/, "").replace(/,/g, "");
  if (!/^\d+(\.\d{1,2})?$/.test(t))
    return { ok: false, error: "Enter dollars, like 20 or 12.50." };
  const usd = Number(t);
  if (usd > MAX_CAP_USD)
    return {
      ok: false,
      error: `The most is $${MAX_CAP_USD.toLocaleString("en-US")} a month.`,
    };
  return { ok: true, micros: Math.round(usd * 1e6) };
}

/** A cap as the field shows it: dollars, without a trailing ".00". */
export const capInput = (micros: number) => String(micros / 1e6);

/**
 * The month's spend against its cap, in words and as a share for a bar.
 *
 * @example
 * spendLine({ spentUsdMicros: 2e6, effectiveMonthlyUsdMicros: 10e6 }); // { text: "$2.00 of $10.00 spent this month", fill: 0.2 }
 */
export function spendLine(
  s: Pick<Settings, "spentUsdMicros" | "effectiveMonthlyUsdMicros">,
) {
  return {
    text: `${formatUsd(s.spentUsdMicros)} of ${formatUsd(s.effectiveMonthlyUsdMicros)} spent this month`,
    fill:
      s.effectiveMonthlyUsdMicros > 0
        ? Math.min(1, s.spentUsdMicros / s.effectiveMonthlyUsdMicros)
        : 1,
  };
}

/**
 * What "Find decisions with AI" can do: on and off, or why it can't be on
 * (the build's provider takes too few calls at once, none is set up, or the
 * plan is Free), in the backend's words.
 *
 * @example
 * aiSwitch({ agentAvailable: false, agentUnavailableReason: "Ollama takes one call at a time." }); // { disabled: true, note: "Ollama takes one call at a time. Insights, changes and leads still appear." }
 */
export function aiSwitch(
  s: Pick<Settings, "agentAvailable" | "agentUnavailableReason">,
): { disabled: boolean; note: string | null } {
  if (s.agentAvailable) return { disabled: false, note: null };
  const why = s.agentUnavailableReason.trim();
  return {
    disabled: true,
    note: `${why ? why.replace(/\.?$/, ". ") : ""}Insights, changes and leads still appear.`,
  };
}

/** The families with `family` muted, or unmuted when it was. */
export const toggleMuted = (
  muted: readonly Family[],
  family: Family,
): Family[] =>
  muted.includes(family)
    ? muted.filter((f) => f !== family)
    : [...muted, family];

/** The families a person may mute: every one a run makes except goal progress and hunts, which a goal turns on. */
export const MUTABLE: readonly Family[] = [
  "volume",
  "breaks",
  "mix",
  "trend",
  "freshness",
  "coverage",
  "flags",
  "concentration",
  "outlier",
  "cycle_time",
  "segment_trend",
  "hub",
  "source_gap",
  "long_trend",
  "cohort",
];
