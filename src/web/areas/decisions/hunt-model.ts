import { ApiError } from "../../api";
import { plural } from "../../kit/util";
import {
  criterionLines,
  type Criteria,
  type Result,
  parseCriteria,
} from "./hunt-criteria";
import type {
  CriterionCount,
  Draft,
  DismissReason,
  Goal,
  HuntCannot,
  HuntLast,
  HuntOutcome,
  Variant,
  VariantWhy,
} from "./model";

// What the hunt authoring page says about a hunt (hunt.tsx): a draft or a
// dry run read against the criteria it came from, the data caveat, the last
// hunt, the suggested variants, and the words a refusal gets. Pure.

/** The reason a failed WFE call carries (google.rpc.ErrorInfo), if any. */
export function errorReason(e: unknown): string | undefined {
  if (!(e instanceof ApiError)) return undefined;
  for (const d of e.details ?? [])
    if (
      d &&
      typeof d === "object" &&
      typeof (d as { reason?: unknown }).reason === "string"
    )
      return (d as { reason: string }).reason;
  return undefined;
}

export type Refusal = {
  // What the page does: say it beside the control (`check`, `moved`), or
  // in its place (`ai`).
  kind:
    | "check"
    | "limit"
    | "rate"
    | "budget"
    | "ai"
    | "off"
    | "moved"
    | "other";
  text: string;
};

/**
 * What a refused draft, dry run, save, confirm or Hunt now says, by what the
 * backend answered: Check's own words for criteria that don't fit, the
 * limits (3 hunts a workspace, 10 goals an ontology; 5 drafts an hour a
 * person, 20 a day a workspace; Hunt now once a day), the month's budget,
 * and criteria that moved under a person.
 *
 * @example
 * refusal(new ApiError("slow down", 429), "draft").text; // "You have used this hour's drafts: …"
 */
export function refusal(
  e: unknown,
  action: "draft" | "hunt_now" | "save" | "other",
): Refusal {
  const reason = errorReason(e);
  const message = e instanceof Error ? e.message : "";
  const status = e instanceof ApiError ? e.status : 0;
  switch (reason) {
    case "FOUNDRY_GOAL_LIMIT":
      return {
        kind: "limit",
        text: "An ontology has at most 10 active goals and a workspace at most 3 hunts. Archive one first.",
      };
    case "FOUNDRY_FINDINGS_BUDGET":
      return {
        kind: "budget",
        text: "This month's budget for finding decisions is spent. Build the criteria by hand, or raise the cap in Settings › Decisions.",
      };
    case "FOUNDRY_FINDINGS_OFF":
      return {
        kind: "off",
        text: "Decisions are switched off for this workspace.",
      };
    case "FOUNDRY_FINDINGS_AI_OFF":
    case "FOUNDRY_FINDINGS_AI_EXCLUDED":
    case "FOUNDRY_AI_NOT_CONFIGURED":
    case "FOUNDRY_PRO_REQUIRED":
      return {
        kind: "ai",
        text: "Drafting needs an AI provider that takes several calls at once. Build the criteria by hand.",
      };
    case "FOUNDRY_FINDINGS_DRAFT_TOO_LARGE":
      return {
        kind: "check",
        text: "This ontology is too large to draft from. Build the criteria by hand.",
      };
    default:
  }
  if (status === 429)
    return action === "hunt_now"
      ? {
          kind: "rate",
          text: "A hunt was asked for in the last day. The next one can start tomorrow.",
        }
      : {
          kind: "rate",
          text: "You have used this hour's drafts (5 an hour each, 20 a day for the workspace). Build the criteria by hand, or try again later.",
        };
  if (status === 409)
    return {
      kind: "moved",
      text: "The criteria changed since you read them. Read them again.",
    };
  if (status === 400 && message) return { kind: "check", text: message };
  return { kind: "other", text: "That didn't go through. Try again." };
}

// ---------------------------------------------------------------- counts

/** A type's name as a noun, singular and plural: "Company" is company, companies. */
export type Noun = readonly [one: string, many: string];
export function nounOf(type: string): Noun {
  const one = type.replace(/([a-z0-9])([A-Z])/g, "$1 $2").toLowerCase();
  if (/[^aeiou]y$/.test(one)) return [one, one.slice(0, -1) + "ies"];
  return [one, /(s|x|ch|sh)$/.test(one) ? one + "es" : one + "s"];
}

/** The type a hunt looks for, from its criteria JSON; "subject" where they aren't shown or don't read. */
export function huntSubject(criteriaJson: string | undefined): string {
  const c =
    criteriaJson === undefined ? undefined : parseCriteria(criteriaJson);
  return c?.ok ? c.value.subject : "subject";
}

/** The count a criterion shows: its dry run's number, or why there is none. */
export function countLine(c: CriterionCount | undefined, noun: Noun): string {
  if (!c) return "";
  if (c.unfilled) return "No source fills this yet";
  if (c.unread) return "Count unknown";
  return plural(c.count, ...noun);
}

export const countsByName = (counts: readonly CriterionCount[]) =>
  new Map(counts.map((c) => [c.name, c]));

export type Caveat =
  // The ontology holds no dated later-success data (the draft said so).
  | "no_success_data"
  // A success criterion that returns no rows or is unfilled.
  | "success_empty"
  // No alternative has a success: "Not pursued" only.
  | "not_pursued";

/**
 * The data caveat a hunt shows (plan §3): "Missed" needs dated evidence of a
 * later success, so a hunt without one (the draft's cannot, a success
 * criterion that returns nothing or is unfilled, or no success at all) can
 * say only "Not pursued".
 *
 * @example
 * dataCaveat(criteria, counts); // "success_empty" when later_round counts 0
 */
export function dataCaveat(
  criteria: Criteria | undefined,
  counts: readonly CriterionCount[],
  cannot?: HuntCannot,
): Caveat | undefined {
  if (cannot === "no_success_data") return "no_success_data";
  if (!criteria) return undefined;
  const successes = criterionLines(criteria).filter(
    (l) => l.role === "success",
  );
  if (successes.length === 0) return "not_pursued";
  const by = countsByName(counts);
  return successes.some((s) => {
    const c = by.get(s.criterion.name);
    return !!c && (c.unfilled || (!c.unread && c.count === 0));
  })
    ? "success_empty"
    : undefined;
}

export const CAVEAT_TEXT: Record<Caveat, string> = {
  no_success_data:
    "This ontology holds no dated later-success data, so leads can only say “Not pursued”, never “Missed”. Add a dated source (a vendor export, an uploaded table, dated documents) to prove what happened after.",
  success_empty:
    "A success criterion finds no dated rows, so leads built on it can say only “Not pursued”. Check that the data that says what happened later is loaded.",
  not_pursued:
    "Without a success criterion this hunt finds what was not pursued, never what was missed.",
};

/** Why a draft couldn't be made, in words. */
export const CANNOT_TEXT: Record<HuntCannot, string> = {
  no_subject_type:
    "The ontology has no type this is about. Build the criteria by hand, or describe a type it holds.",
  no_decision_data:
    "The ontology holds no data of the decision this hunt is about, so there is nothing to anchor it on.",
  no_success_data:
    "The ontology holds no dated later-success data: leads can say “Not pursued”, never “Missed”.",
};

// ---------------------------------------------------------------- drafts

/** A draft read for review: its criteria, parsed, with the counts by name. */
export type DraftReview =
  | {
      kind: "cannot";
      why: HuntCannot;
      text: string;
      caveat: Caveat | undefined;
    }
  | {
      kind: "draft";
      criteria: Result<Criteria>;
      counts: Map<string, CriterionCount>;
      warnings: string[];
      caveat: Caveat | undefined;
    };

/**
 * A draft as the page reviews it. A draft whose criteria don't parse is shown
 * as such and can't be confirmed.
 *
 * @example
 * draftReview({ kind: "cannot", why: "no_success_data" }).kind; // "cannot"
 */
export function draftReview(d: Draft): DraftReview {
  if (d.kind === "cannot")
    return {
      kind: "cannot",
      why: d.why,
      text: CANNOT_TEXT[d.why],
      caveat: dataCaveat(undefined, [], d.why),
    };
  const criteria = parseCriteria(d.criteriaJson);
  return {
    kind: "draft",
    criteria,
    counts: countsByName(d.counts),
    warnings: d.warnings,
    caveat: dataCaveat(criteria.ok ? criteria.value : undefined, d.counts),
  };
}

/** Whether criteria may be confirmed: they read, every match returns someone, and no Check refusal is open. */
export function confirmable(
  criteria: Result<Criteria>,
  refused: Refusal | undefined,
  counts: ReadonlyMap<string, CriterionCount>,
): boolean {
  if (!criteria.ok || refused?.kind === "check") return false;
  return criterionLines(criteria.value).every((l) => {
    const c = counts.get(l.criterion.name);
    return (
      !!c && (l.role !== "match" || (!c.unfilled && (c.unread || c.count > 0)))
    );
  });
}

// ---------------------------------------------------------------- last hunt

const OUTCOME_TEXT: Record<HuntOutcome, string> = {
  ran: "Ran",
  unchanged: "Nothing had changed, so nothing was re-run",
  no_ai: "Ran the criteria; the AI hunter was off",
  budget: "Ran the criteria; the month's budget for the AI hunter was spent",
  paused: "Paused: the database is busy, starting or paused",
};

/**
 * The last hunt in a line or two: the outcome, how many anchor rows it
 * reached of how many (a partial grantee gets the outcome only) and how much
 * of what matched and was passed on has any success data.
 *
 * @example
 * lastHuntLines({ outcome: "ran", reached: 120, of: 400, successCoverage: 0.4 }, "company");
 * // ["Ran", "Reached 120 of 400", "Success data covers 40% of the companies that matched and were passed on"]
 */
export function lastHuntLines(
  last: HuntLast | undefined,
  noun: Noun,
): string[] {
  if (!last) return ["Not hunted yet"];
  return [
    OUTCOME_TEXT[last.outcome],
    ...(last.reached !== undefined && last.of !== undefined
      ? [
          last.reached >= last.of
            ? `Reached all ${last.of}`
            : `Reached ${last.reached} of ${last.of}`,
        ]
      : []),
    ...(last.successCoverage !== undefined
      ? [
          `Success data covers ${Math.round(last.successCoverage * 100)}% of the ${noun[1]} that matched and were passed on`,
        ]
      : []),
  ];
}

// ---------------------------------------------------------------- variants

const WHY_TEXT: Record<VariantWhy, string> = {
  widen: "Widen",
  narrow: "Narrow",
  path: "New path",
  synonym: "Another name",
};
export const variantWhy = (v: Variant) => WHY_TEXT[v.why];

/**
 * A suggested variant's headline: how many subjects it would add, or the
 * narrowing it makes.
 *
 * @example
 * variantTitle({ why: "widen", newSubjects: 7 }, ["company", "companies"]); // "Suggested: +7 companies"
 */
export function variantTitle(
  v: Pick<Variant, "why" | "newSubjects">,
  noun: Noun,
): string {
  return v.why === "narrow"
    ? "Suggested: a narrower search"
    : `Suggested: +${plural(v.newSubjects, ...noun)}`;
}

/** A variant is confirmed only against the criteria it was proposed on. */
export const variantCurrent = (
  v: Pick<Variant, "baseRev">,
  goal: Pick<Extract<Goal, { kind: "hunt" }>, "rev">,
) => v.baseRev === goal.rev;

/** At least 10 dismissals, half of them "not a fit": offer to refine the criteria. */
export function refineOffered(dismissed: readonly DismissReason[]): boolean {
  return (
    dismissed.length >= 10 &&
    dismissed.filter((r) => r === "not_a_fit").length * 2 >= dismissed.length
  );
}
