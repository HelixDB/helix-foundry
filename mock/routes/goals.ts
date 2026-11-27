import { randomBytes } from "node:crypto";
import { fail, now, type MockReply, type MockRoute } from "../http";
import { onReset } from "../state";
import { wired } from "../findings/wire";
import {
  GOALS_ACTIVE,
  HUNTS_ACTIVE,
  MAX_GOAL_TEXT,
  goalsOf,
  huntWords,
  newGoal,
  parseCriteria,
  pendingVariants,
  roles,
  sample,
  type Criteria,
  type StoredGoal,
} from "../findings/goals";
import {
  archiveGoalFindings,
  goldenOf,
  knobs,
  settingsOf,
} from "../findings/store";
import type {
  Goal,
  GoalDirection,
  GoalMetric,
  HuntCannot,
  HuntCriterionCount,
  HuntOutcome,
  HuntSample,
} from "../findings/types";
import {
  findingsOn,
  isReplied,
  type Admitter,
  managerOnly,
  scopeOf,
  whole,
  type Scope,
  type Viewer,
} from "../findings/viewer";
import { foundryPrecondition } from "./ai";
import { readCurrent } from "./loads";
import { SEED_ONTOLOGY, workspaceOntologies } from "./ontologies";

// The goals routes (api/goals.go, hunt.go, hunt_draft.go): metric and hunt
// goals, a hunt's dry run and AI draft, its suggested variants. Goals live
// in memory per ontology; the seeded ontology starts with the golden's two.
// A viewer sees what the backend shows it: owners and admins a hunt's
// variants and next run, whole viewers its counts, a partial grantee a
// hunt's text alone.

const BASE = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";
const DRAFTS_PER_HOUR = 5,
  DRAFTS_PER_DAY = 20,
  HUNT_EVERY_MS = 24 * 60 * 60_000;
const DIRECTIONS = new Set<string>([
  "FOUNDRY_GOAL_DIRECTION_INCREASE",
  "FOUNDRY_GOAL_DIRECTION_DECREASE",
  "FOUNDRY_GOAL_DIRECTION_HOLD",
]);
const OUTCOMES: Record<NonNullable<typeof knobs.findingsHunt>, HuntOutcome> = {
  ran: "FOUNDRY_HUNT_OUTCOME_RAN",
  unchanged: "FOUNDRY_HUNT_OUTCOME_UNCHANGED",
  no_ai: "FOUNDRY_HUNT_OUTCOME_NO_AI",
  budget: "FOUNDRY_HUNT_OUTCOME_BUDGET",
};
const CROCKFORD = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
/** A goal's id: 26 Crockford characters, a ULID's. */
const ulid = () => [...randomBytes(26)].map((b) => CROCKFORD[b % 32]).join("");
const drafts: { at: number; user: string; workspace: string }[] = [];
onReset(() => {
  drafts.length = 0;
});

/** The goal as a viewer is shown it. */
function shownGoal(
  g: StoredGoal,
  v: Viewer,
  admitted: Admitter = () => true,
): Goal {
  const { decided: _decided, huntedAt: _huntedAt, ...out } = g;
  const goal: Goal = structuredClone(out);
  if (!whole(v)) delete goal.watching;
  // A partial grantee sees a metric only while its query is whole for them,
  // and a hunt's criteria only while every criterion's query is: else the
  // goal's text alone.
  if (goal.metric && !admitted({ query: JSON.parse(goal.metric.queryJson) }))
    delete goal.metric;
  if (goal.hunt && !whole(v)) {
    const criteria = parseCriteria(goal.hunt.criteriaJson ?? "");
    if (
      typeof criteria === "string" ||
      !roles(criteria).every(({ c }) =>
        c.any.every((q) => admitted({ query: q })),
      )
    )
      delete goal.hunt;
  }
  if (goal.hunt) {
    if (!whole(v) && goal.hunt.last) {
      delete goal.hunt.last.reached;
      delete goal.hunt.last.of;
      delete goal.hunt.last.successCoverage;
    }
    if (v.manager && knobs.findingsVariant) {
      const variants = pendingVariants(g);
      if (variants.length) goal.hunt.variants = variants;
      goal.hunt.nextHuntAt ??= new Date(
        Date.now() + 6 * 3600_000,
      ).toISOString();
    } else {
      delete goal.hunt.variants;
      delete goal.hunt.nextHuntAt;
    }
  }
  return goal;
}

/** Reads one typed query of the load and counts it as a dry run does. */
function criterionCounts(
  ontologyId: string,
  c: Criteria,
): HuntCriterionCount[] | MockReply {
  const out: HuntCriterionCount[] = [];
  for (const { c: x } of roles(c)) {
    const answers = readCurrent(
      ontologyId,
      x.any.map((q) => ({ query: q })),
    );
    if (!answers)
      return fail(
        "FAILED_PRECONDITION",
        "load the ontology before it is measured",
      );
    if (typeof answers === "string")
      return fail("INVALID_ARGUMENT", `the criteria don't read: ${answers}`);
    let count = 0,
      unfilled = false;
    const samples: HuntSample[] = [];
    for (const a of answers as unknown as Record<string, any>[]) {
      if (a.error)
        return a.error.code === "invalid"
          ? fail(
              "INVALID_ARGUMENT",
              `the criteria don't fit the ontology: ${a.error.message}`,
            )
          : fail(
              "FAILED_PRECONDITION",
              `criterion "${x.name}" can't be read now: the engine answered "${a.error.code}"`,
            );
      const r = a.ok?.result;
      if (r?.kind !== "rows")
        return fail(
          "INVALID_ARGUMENT",
          `criterion "${x.name}" doesn't return rows: the query returns ${r?.kind}`,
        );
      count += Math.max(Number(r.total ?? 0), r.rows.length);
      unfilled ||= !!a.ok?.unfilled?.length;
      for (const row of r.rows as {
        cells: { type: string; id: string; name: string }[];
      }[])
        if (samples.length < 5 && row.cells[0])
          samples.push(
            sample(row.cells[0].type, row.cells[0].id, row.cells[0].name),
          );
    }
    out.push({
      name: x.name,
      count: String(count),
      ...(unfilled ? { unfilled } : {}),
      ...(samples.length ? { samples } : {}),
    });
  }
  return out;
}

/** What a hunt's criteria JSON checks to, or the refusal. */
function checkedHunt(
  s: Scope,
  raw: unknown,
): { c: Criteria; json: string; counts: HuntCriterionCount[] } | MockReply {
  if (typeof raw !== "string" || !raw || raw.length > 256 << 10)
    return fail("INVALID_ARGUMENT", `criteria_json is 1 to ${256 << 10} bytes`);
  const c = parseCriteria(raw);
  if (typeof c === "string")
    return fail("INVALID_ARGUMENT", `the criteria don't read: ${c}`);
  if (!s.loadId)
    return fail(
      "FAILED_PRECONDITION",
      "load the ontology before it is measured",
    );
  const counts = criterionCounts(s.o.id, c);
  if (!Array.isArray(counts)) return counts;
  return { c, json: JSON.stringify(c), counts };
}

/** A metric as a person wrote it, read once, or the refusal. */
function checkedMetric(s: Scope, m: unknown): GoalMetric | MockReply {
  const b = (m ?? {}) as Partial<GoalMetric>;
  const query = String(b.queryJson ?? "");
  if (query.length > 32 << 10)
    return fail("INVALID_ARGUMENT", `query_json is over ${32 << 10} bytes`);
  let q: Record<string, unknown>;
  try {
    q = JSON.parse(query);
    if (
      !q ||
      typeof q !== "object" ||
      Array.isArray(q) ||
      !Object.keys(q).length
    )
      throw new Error();
  } catch {
    return fail("INVALID_ARGUMENT", "a metric's query is a typed query object");
  }
  if (b.pointer !== "/count" && b.pointer !== "/value")
    return fail(
      "INVALID_ARGUMENT",
      `a metric reads /count or /value, not "${b.pointer ?? ""}"`,
    );
  const t = b.target;
  if (t) {
    if (!/^-?\d+(\.\d+)?$/.test(t.value ?? "") || !DIRECTIONS.has(t.direction))
      return fail(
        "INVALID_ARGUMENT",
        "a target has a decimal value and a direction",
      );
    if (t.by !== undefined && !/^\d{4}-\d{2}-\d{2}$/.test(t.by))
      return fail("INVALID_ARGUMENT", "a target's by is a date, YYYY-MM-DD");
  }
  if (!s.loadId)
    return fail(
      "FAILED_PRECONDITION",
      "load the ontology before it is measured",
    );
  const read = readCurrent(s.o.id, [{ query: q }]);
  if (typeof read === "string") return fail("INVALID_ARGUMENT", read);
  const answered = read?.[0] as Record<string, any> | undefined;
  if (answered?.error)
    return fail(
      "INVALID_ARGUMENT",
      `the query can't be measured: the engine answered "${answered.error.code}"`,
    );
  const value = answered?.ok?.result?.[b.pointer.slice(1)];
  if (typeof value !== "number")
    return fail(
      "INVALID_ARGUMENT",
      `the query answers no number at ${b.pointer}: nothing at ${b.pointer}`,
    );
  return {
    queryJson: query,
    pointer: b.pointer,
    ...(t ? { target: { ...t } } : {}),
  };
}

const goalText = (raw: unknown): string | MockReply => {
  const text = String(raw ?? "").trim();
  if (!text) return fail("INVALID_ARGUMENT", "text is required");
  if ([...text].length > MAX_GOAL_TEXT)
    return fail(
      "INVALID_ARGUMENT",
      `text is longer than ${MAX_GOAL_TEXT} characters`,
    );
  return text;
};

const limit = (s: Scope): MockReply =>
  foundryPrecondition(
    s.o.workspaceId,
    "FOUNDRY_GOAL_LIMIT",
    `an ontology has at most ${GOALS_ACTIVE} active goals and a workspace ${HUNTS_ACTIVE} hunts: archive one first`,
  );

function goalLimits(s: Scope, hunt: boolean): MockReply | undefined {
  const active = goalsOf(s.o.id, s.o.id === SEED_ONTOLOGY).filter(
    (g) => !g.archived,
  );
  const hunts = workspaceOntologies(s.o.workspaceId)
    .flatMap((o) => goalsOf(o.id, o.id === SEED_ONTOLOGY))
    .filter((g) => !g.archived && g.hunt);
  return active.length >= GOALS_ACTIVE || (hunt && hunts.length >= HUNTS_ACTIVE)
    ? limit(s)
    : undefined;
}

/** The goal of the route, an active one of the ontology, or the refusal. */
function activeGoal(s: Scope, goalId: string): StoredGoal | MockReply {
  const g = goalsOf(s.o.id, s.o.id === SEED_ONTOLOGY).find(
    (x) => x.id === goalId,
  );
  return g && !g.archived ? g : fail("NOT_FOUND", "goal not found");
}
const isGoal = (x: StoredGoal | MockReply): x is StoredGoal => "decided" in x;

/**
 * Hunt now: asks the hunt goal's criteria pass and hunter, at most once a day
 * per goal, and says how it went by the `findingsHunt` knob. Returns the
 * request's time, or the refusal.
 */
export function huntNow(
  ontologyId: string,
  goalId: string,
  at: number,
): number | MockReply {
  const g = goalsOf(ontologyId, ontologyId === SEED_ONTOLOGY).find(
    (x) => x.id === goalId,
  );
  if (!g || g.archived || !g.hunt)
    return fail(
      "NOT_FOUND",
      "goal not found: only an active hunt can be hunted",
    );
  if (g.huntedAt && at - g.huntedAt < HUNT_EVERY_MS) {
    const s = Math.round((HUNT_EVERY_MS - (at - g.huntedAt)) / 1000);
    return fail(
      "RESOURCE_EXHAUSTED",
      `too many hunt requests: try again in ${Math.floor(s / 3600)}h${Math.floor((s % 3600) / 60)}m${s % 60}s`,
    );
  }
  g.huntedAt = at;
  const outcome = OUTCOMES[knobs.findingsHunt ?? "ran"];
  const last = g.hunt.last;
  g.hunt.last = {
    outcome,
    reached: last?.reached ?? 0,
    of: last?.of ?? 0,
    successCoverage: last?.successCoverage ?? 0,
    at: new Date(at).toISOString(),
  };
  return at;
}

export const goalsRoutes: MockRoute[] = [
  {
    method: "GET",
    path: `${BASE}/goals`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const archived = req.query.get("archived") === "true";
      return wired("v1ListFoundryGoalsResponse", {
        goals: goalsOf(s.o.id, s.o.id === SEED_ONTOLOGY)
          .filter((g) => !!g.archived === archived)
          .map((g) => shownGoal(g, s.v, s.admitted)),
      });
    },
  },
  {
    method: "POST",
    path: `${BASE}/goals`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const denied = managerOnly(s);
      if (denied) return denied;
      const text = goalText(req.body?.text);
      if (typeof text !== "string") return text;
      const g = newGoal(s.o.id, ulid(), text, s.v.userId);
      const b = req.body ?? {};
      if (b.metric) {
        const m = checkedMetric(s, b.metric);
        if (isReply(m)) return m;
        g.metric = m;
      } else if (b.hunt) {
        const h = checkedHunt(s, b.hunt.criteriaJson);
        if (isReply(h)) return h;
        g.hunt = { criteriaJson: h.json, words: huntWords(h.c), rev: 1 };
      }
      const full = goalLimits(s, !!g.hunt);
      if (full) return full;
      goalsOf(s.o.id, s.o.id === SEED_ONTOLOGY).push(g);
      return wired("v1FoundryGoalResponse", {
        goal: shownGoal(g, { ...s.v, manager: true, partial: false }),
      });
    },
  },
  {
    method: "PATCH",
    path: `${BASE}/goals/{goalId}`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const denied = managerOnly(s);
      if (denied) return denied;
      const g = activeGoal(s, req.params.goalId!);
      if (!isGoal(g)) return g;
      const b = req.body ?? {};
      let text: string | undefined;
      if (b.text !== undefined) {
        const t = goalText(b.text);
        if (typeof t !== "string") return t;
        text = t;
      }
      let metric: GoalMetric | undefined;
      let hunt: { c: Criteria; json: string } | undefined;
      if (b.metric) {
        if (g.hunt)
          return foundryPrecondition(
            s.o.workspaceId,
            "FOUNDRY_GOAL_KIND",
            "a hunt can't become a metric: archive it and make a goal",
          );
        const m = checkedMetric(s, b.metric);
        if (isReply(m)) return m;
        metric = m;
      } else if (b.hunt) {
        if (g.metric)
          return foundryPrecondition(
            s.o.workspaceId,
            "FOUNDRY_GOAL_KIND",
            "a metric can't become a hunt: archive it and make a goal",
          );
        const h = checkedHunt(s, b.hunt.criteriaJson);
        if (isReply(h)) return h;
        hunt = h;
      }
      if (text === undefined && !metric && !hunt)
        return fail(
          "INVALID_ARGUMENT",
          "nothing to change: give a text or a measure",
        );
      if (
        b.expectedRev !== undefined &&
        g.hunt &&
        Number(b.expectedRev) !== g.hunt.rev
      )
        return fail(
          "ABORTED",
          "the goal changed since you read it: read it again",
        );
      if (text !== undefined) g.text = text;
      if (metric) g.metric = metric;
      if (hunt)
        g.hunt = {
          ...g.hunt,
          criteriaJson: hunt.json,
          words: huntWords(hunt.c),
          rev: (g.hunt?.rev ?? 0) + 1,
        };
      g.updatedAt = now();
      return wired("v1FoundryGoalResponse", {
        goal: shownGoal(g, { ...s.v, manager: true, partial: false }),
      });
    },
  },
  {
    method: "POST",
    path: `${BASE}/goals/{goalId}:archive`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const denied = managerOnly(s);
      if (denied) return denied;
      const g = activeGoal(s, req.params.goalId!);
      if (!isGoal(g)) return g;
      g.archived = true;
      g.updatedAt = now();
      archiveGoalFindings(s.o.id, g.id);
      return wired("v1FoundryGoalResponse", {
        goal: shownGoal(g, { ...s.v, manager: true, partial: false }),
      });
    },
  },
  {
    method: "POST",
    path: `${BASE}/goals:dry-run`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const denied = managerOnly(s);
      if (denied) return denied;
      const h = checkedHunt(s, req.body?.criteriaJson);
      if (isReply(h)) return h;
      return wired("v1DryRunFoundryHuntResponse", {
        words: huntWords(h.c),
        counts: h.counts,
        warnings: [],
      });
    },
  },
  {
    method: "POST",
    path: `${BASE}/goals:draft-hunt`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const denied = managerOnly(s);
      if (denied) return denied;
      const text = goalText(req.body?.text);
      if (typeof text !== "string") return text;
      const ws = s.o.workspaceId,
        set = settingsOf(ws);
      if (!findingsOn(ws))
        return foundryPrecondition(
          ws,
          "FOUNDRY_FINDINGS_OFF",
          "findings are switched off for this workspace",
        );
      if (!set.agentEnabled)
        return foundryPrecondition(
          ws,
          "FOUNDRY_FINDINGS_AI_OFF",
          "finding decisions with AI is off: the workspace's owner turns it on in Settings",
        );
      if (knobs.findingsAgent === false)
        return foundryPrecondition(
          ws,
          "FOUNDRY_AI_NOT_CONFIGURED",
          "no AI provider is set up for this workspace",
        );
      if (knobs.findingsAgent === "excluded")
        return foundryPrecondition(
          ws,
          "FOUNDRY_FINDINGS_AI_EXCLUDED",
          "Decisions need an AI provider that takes several calls at once; insights, changes and leads still appear",
        );
      if (!s.loadId)
        return fail(
          "FAILED_PRECONDITION",
          "load the ontology before it is measured",
        );
      const at = Date.now();
      const mine = drafts.filter(
        (d) => d.workspace === ws && at - d.at < 24 * 3600_000,
      );
      if (
        mine.filter((d) => d.user === s.v.userId && at - d.at < 3600_000)
          .length >= DRAFTS_PER_HOUR
      )
        return fail(
          "RESOURCE_EXHAUSTED",
          "too many draft requests: try again later",
        );
      if (mine.length >= DRAFTS_PER_DAY)
        return fail(
          "RESOURCE_EXHAUSTED",
          "too many draft requests: try again later",
        );
      if (knobs.findingsSpent)
        return foundryPrecondition(
          ws,
          "FOUNDRY_FINDINGS_BUDGET",
          "this workspace has used this month's findings budget: write the criteria with the builder, or try again next month",
        );
      drafts.push({ at, user: s.v.userId, workspace: ws });
      if (knobs.findingsDraft === "cannot")
        return wired("v1DraftFoundryHuntResponse", {
          cannot: "FOUNDRY_HUNT_CANNOT_NO_SUCCESS_DATA" satisfies HuntCannot,
        });
      const seed = goldenOf().goals.find((g) => g.hunt)!.hunt!;
      const h = checkedHunt(s, seed.criteriaJson);
      if (isReply(h)) return h;
      const counts =
        knobs.findingsDraft === "unfilled"
          ? h.counts.map((c) => ({ ...c, unfilled: true }))
          : h.counts;
      return wired("v1DraftFoundryHuntResponse", {
        draft: {
          criteriaJson: h.json,
          words: huntWords(h.c),
          counts,
          warnings: [],
          usdMicros: "18000",
        },
      });
    },
  },
  {
    method: "POST",
    path: `${BASE}/goals/{goalId}/variants/{variant}:confirm`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const denied = managerOnly(s);
      if (denied) return denied;
      const g = activeGoal(s, req.params.goalId!);
      if (!isGoal(g)) return g;
      if (!g.hunt)
        return foundryPrecondition(
          s.o.workspaceId,
          "FOUNDRY_GOAL_KIND",
          "only a hunt has suggested changes",
        );
      const v = (goldenOf().variants[g.id] ?? []).find(
        (x) => x.variant === req.params.variant,
      );
      if (!v || !knobs.findingsVariant)
        return fail("NOT_FOUND", "variant not found");
      if (g.decided.has(v.variant))
        return foundryPrecondition(
          s.o.workspaceId,
          "FOUNDRY_VARIANT_DECIDED",
          "the variant was decided already",
        );
      if (Number(req.body?.rev) !== g.hunt.rev || v.baseRev !== g.hunt.rev)
        return fail(
          "ABORTED",
          "the hunt's criteria changed since this was suggested: read the goal again",
        );
      const h = checkedHunt(s, v.criteriaJson);
      if (isReply(h)) return h;
      g.decided.set(v.variant, "confirmed");
      g.hunt = {
        ...g.hunt,
        criteriaJson: h.json,
        words: huntWords(h.c),
        rev: g.hunt.rev + 1,
      };
      g.updatedAt = now();
      return wired("v1FoundryGoalResponse", {
        goal: shownGoal(g, { ...s.v, manager: true, partial: false }),
      });
    },
  },
  {
    method: "POST",
    path: `${BASE}/goals/{goalId}/variants/{variant}:dismiss`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const denied = managerOnly(s);
      if (denied) return denied;
      const g = activeGoal(s, req.params.goalId!);
      if (!isGoal(g)) return g;
      if (!g.hunt)
        return foundryPrecondition(
          s.o.workspaceId,
          "FOUNDRY_GOAL_KIND",
          "only a hunt has suggested changes",
        );
      const v = (goldenOf().variants[g.id] ?? []).find(
        (x) => x.variant === req.params.variant,
      );
      if (!v || !knobs.findingsVariant)
        return fail("NOT_FOUND", "variant not found");
      if (g.decided.has(v.variant))
        return foundryPrecondition(
          s.o.workspaceId,
          "FOUNDRY_VARIANT_DECIDED",
          "the variant was decided already",
        );
      g.decided.set(v.variant, "dismissed");
      g.updatedAt = now();
      return wired("v1FoundryGoalResponse", {
        goal: shownGoal(g, { ...s.v, manager: true, partial: false }),
      });
    },
  },
];

const isReply = (x: unknown): x is MockReply =>
  !!x && typeof x === "object" && "status" in x && "body" in x;

export type { GoalDirection };
