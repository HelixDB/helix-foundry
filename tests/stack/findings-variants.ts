import type { Json } from "./findings-api";

// The VC fixture's planted variants as a hunt's pending list shows them (the goal's `hunt.variants`): V7 adds the
// synonym value "Developer Tools" to a sector condition, V6 adds an alternative walking `founded`.
export const PLANTED_VARIANTS = ["V7", "V6"] as const;
export type PlantedVariant = (typeof PLANTED_VARIANTS)[number];

const marks: Record<PlantedVariant, string> = {
  V7: "Developer Tools",
  V6: '"founded"',
};

// nextPlanted is the pending variant, the one named first when the recorder was told which to confirm first and it is
// pending, else the first in the order the hunter proposed them (most new subjects first), that adds a
// planted change the criteria do not hold and that is not decided yet (`confirmed` holds the ids confirmed or refused). A variant's criteria are the confirmed ones with
// its change, so what it adds is what the current criteria lack. Confirming moves the criteria's revision and drops the
// other suggestions (plan §6: a confirm is refused once the revision moved), so the caller confirms this one and asks the
// hunter again for the next: a change the criteria then have no room for (they hold at most 16 queries) is refused by the
// hunter and never appears, and the caller stops there.
export function nextPlanted(
  pending: Json[],
  criteriaJson: string,
  confirmed: string[],
  first?: PlantedVariant,
): { id: PlantedVariant; variant: Json } | undefined {
  const ids = first
    ? [first, ...PLANTED_VARIANTS.filter((id) => id !== first)]
    : [...PLANTED_VARIANTS];
  if (first && !confirmed.length) {
    const named = pending.find((v) => v.criteriaJson?.includes(marks[first]));
    if (named && !criteriaJson.includes(marks[first]))
      return { id: first, variant: named };
  }
  for (const variant of pending) {
    for (const id of ids) {
      if (confirmed.includes(id) || criteriaJson.includes(marks[id])) continue;
      if (variant.criteriaJson?.includes(marks[id])) return { id, variant };
    }
  }
  return undefined;
}

// The recorder's closed reasons a planted variant was not confirmed (scorer: score.Reason).
export type Reason =
  | "not_proposed"
  | "refused_for_room"
  | "refused"
  | "pending";

// What each planted change costs the criteria: queries it adds, and the hunter's delta kind that makes it.
const costs: Record<PlantedVariant, { queries: number; kind: string }> = {
  V7: { queries: 1, kind: "add_values" },
  V6: { queries: 3, kind: "add_alternative" },
};
const MAX_QUERIES = 16;

// queryCount is the queries a hunt's criteria hold: the branches of every criterion's `any`.
export function queryCount(criteriaJson: string): number {
  const c = JSON.parse(criteriaJson) as {
    match?: { any?: unknown[] }[];
    alternatives?: {
      anchor?: Record<string, { any?: unknown[] }>;
      absent?: { any?: unknown[] }[];
      success?: { any?: unknown[] } | null;
    }[];
  };
  const n = (cr?: { any?: unknown[] } | null) => cr?.any?.length ?? 0;
  let total = (c.match ?? []).reduce((a, m) => a + n(m), 0);
  for (const alt of c.alternatives ?? [])
    total +=
      Object.values(alt.anchor ?? {}).reduce((a, x) => a + n(x), 0) +
      (alt.absent ?? []).reduce((a, x) => a + n(x), 0) +
      n(alt.success);
  return total;
}

// proposedIn are the planted changes a pending list carries that the criteria it was proposed on do not.
export function proposedIn(
  pending: Json[],
  criteriaJson: string,
): PlantedVariant[] {
  return PLANTED_VARIANTS.filter(
    (id) =>
      !criteriaJson.includes(marks[id]) &&
      pending.some((v) => v.criteriaJson?.includes(marks[id])),
  );
}

// attemptsOf are the hunter's variant calls (kind, closed outcome) the dump's goal row of the hunt keeps from its last
// pass; none when the row holds none.
export function attemptsOf(
  goalsJsonl: string,
  goalId: string,
): { kind: string; outcome: string }[] {
  for (const line of goalsJsonl.split("\n")) {
    if (!line.trim()) continue;
    const g = JSON.parse(line) as Json;
    if (g.id !== goalId) continue;
    const attempts = g.last_hunt?.hunter?.attempts;
    return Array.isArray(attempts)
      ? attempts.map((a: Json) => ({
          kind: String(a.kind),
          outcome: String(a.outcome),
        }))
      : [];
  }
  return [];
}

// RefusedConfirm is a confirm call code refused: its HTTP status and the queries the criteria held when it was made.
export type RefusedConfirm = { status: number; queries: number };

// unconfirmedReasons says, for each planted variant that is not confirmed, why, from what the recorder saw: the confirm
// calls code refused, the variants still pending, the hunter's stored attempts and the room the final criteria leave.
// `refused_for_room` is the bound of 16 queries only: a confirm refused 400, or an attempt refused as `bad_delta` or
// `check` (where the hunter's apply and the criteria's own check hold the bound), while the criteria had no room for
// the change's queries. The hunter's `no_room` is the three places for variants, not the criteria's queries, so it is
// `refused` like any other refusal; a confirm refused 409 (the revision moved) leaves the variant `pending`.
// Closed values, never model text.
export function unconfirmedReasons(
  confirmed: string[],
  seen: {
    everProposed: string[];
    pending: Json[];
    criteriaJson: string;
    attempts: { kind: string; outcome: string }[];
    refusedConfirm: Partial<Record<PlantedVariant, RefusedConfirm>>;
  },
): Record<string, Reason> {
  const out: Record<string, Reason> = {};
  for (const id of PLANTED_VARIANTS) {
    if (confirmed.includes(id)) continue;
    const call = seen.refusedConfirm[id];
    const mine = seen.attempts.filter((a) => a.kind === costs[id].kind);
    const noRoom =
      queryCount(seen.criteriaJson) + costs[id].queries > MAX_QUERIES;
    if (call !== undefined)
      out[id] =
        call.status !== 400
          ? "pending"
          : call.queries + costs[id].queries > MAX_QUERIES
            ? "refused_for_room"
            : "refused";
    else if (seen.pending.some((v) => v.criteriaJson?.includes(marks[id])))
      out[id] = "pending";
    else if (mine.length)
      out[id] =
        noRoom &&
        mine.some((a) => a.outcome === "bad_delta" || a.outcome === "check")
          ? "refused_for_room"
          : "refused";
    else
      out[id] =
        seen.everProposed.includes(id) && noRoom
          ? "refused_for_room"
          : "not_proposed";
  }
  return out;
}
