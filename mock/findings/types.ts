// The findings and goals REST shapes the mock serves, as
// contract/foundry.swagger.json names them (enums are NAMES, int64 are strings,
// a segment is a text or a value). The unit tests hold every answer to the
// swagger's definitions.

type P = "FOUNDRY_FINDING_";
type Enum<Prefix extends string, Names extends string> = `${Prefix}${Names}`;

export type FindingKind = Enum<
  `${P}KIND_`,
  "INSIGHT" | "CHANGE" | "DECISION" | "LEAD" | "EMERGING"
>;
export type FindingTab = Enum<`${P}TAB_`, "DECISIONS" | "HEALTH" | "LEADS">;
export type FindingStatus = Enum<
  `${P}STATUS_`,
  "NEW" | "ACKNOWLEDGED" | "ACCEPTED" | "DISMISSED" | "STALE"
>;
export type FindingFamily = Enum<
  `${P}FAMILY_`,
  | "VOLUME"
  | "BREAKS"
  | "MIX"
  | "TREND"
  | "FRESHNESS"
  | "COVERAGE"
  | "FLAGS"
  | "CONCENTRATION"
  | "OUTLIER"
  | "CYCLE_TIME"
  | "SEGMENT_TREND"
  | "HUB"
  | "SOURCE_GAP"
  | "GOAL_PROGRESS"
  | "LONG_TREND"
  | "COHORT"
  | "HUNT"
>;
export type FindingOrigin = Enum<
  `${P}ORIGIN_`,
  "DETECTOR" | "AGENT" | "SEEDED"
>;
export type FindingChallenge = Enum<
  `${P}CHALLENGE_`,
  "NONE" | "SURVIVED" | "UNCHALLENGED" | "CHALLENGED"
>;
export type FindingDirection = Enum<`${P}DIRECTION_`, "UP" | "DOWN">;
export type FindingActionKind = Enum<
  `${P}ACTION_KIND_`,
  "INVESTIGATE" | "CONTACT" | "PRIORITIZE" | "FIX" | "STOP"
>;
export type FindingStaleReason = Enum<
  `${P}STALE_REASON_`,
  | "NOT_REFOUND"
  | "NOT_MEASURABLE"
  | "NOT_RECHECKED"
  | "DATA_CHANGED"
  | "TIME_PASSED"
  | "SCHEMA_GONE"
  | "UNREADABLE"
  | "FLIPPED"
  | "CROWDED_OUT"
  | "GOAL_CHANGED"
  | "GOAL_ARCHIVED"
  | "SUBJECT_GONE"
  | "ACTED"
>;
export type DismissReason =
  | "FOUNDRY_DISMISS_REASON_NOT_A_FIT"
  | "FOUNDRY_DISMISS_REASON_ALREADY_HANDLED"
  | "FOUNDRY_DISMISS_REASON_WRONG_MATCH";
export type RunStatus = Enum<
  `${P}RUN_STATUS_`,
  | "RUNNING"
  | "PUBLISHED"
  | "INCOMPLETE"
  | "PAUSED"
  | "DEFERRED"
  | "FAILED"
  | "STALE"
>;
export type RunReason = Enum<
  `${P}RUN_REASON_`,
  "FULL" | "MANUAL" | "HUNT" | "RECHECK"
>;
export type AgentState = Enum<`${P}AGENT_STATE_`, "RAN" | "SKIPPED" | "PAUSED">;

export type Segment =
  | { text: string }
  | {
      value: {
        display: string;
        slot: string;
        evidence: string;
        pointer: string;
      };
    };

export type Entity = { type: string; id: string; label?: string };

export type Flip =
  | { threshold: { claim: string; marginJson: string } }
  | { verified: { removalJson: string; impact: string; pred: string } };

export type Option = {
  id: string;
  label: string;
  servesGoalId?: string;
  cost?: string;
  doNothing?: boolean;
};

export type Finding = {
  fingerprint: string;
  kind: FindingKind;
  family: FindingFamily;
  tab: FindingTab;
  status: FindingStatus;
  origin: FindingOrigin;
  challenge: FindingChallenge;
  segments: Segment[];
  score: {
    score: number;
    relevance: number;
    magnitude: number;
    confidence: number;
    novelty: number;
  };
  targets: Entity[];
  insight?: { claims: string[] };
  change?: {
    before: string;
    after: string;
    dir: FindingDirection;
    claims: string[];
  };
  decision?: {
    action: FindingActionKind;
    actionTargets: Entity[];
    options: Option[];
    goalId: string;
    restsOn: string[];
    flips: Flip[];
    tradeoff: string;
  };
  lead?: {
    goalId: string;
    subject: Entity;
    criteriaRev: number;
    alt: number;
    match: string[];
    gap: string[];
    success?: string;
  };
  emerging?: {
    claims: string[];
    since: string;
    loads: number;
    dir?: FindingDirection;
  };
  accepted?: {
    optionId: string;
    proofHash: string;
    byUserId: string;
    at: string;
  };
  dismissReason?: DismissReason;
  stale?: {
    reason: FindingStaleReason;
    detail?: Record<string, unknown>;
    was: FindingStatus;
    at: string;
  };
  decidedByUserId?: string;
  decidedAt?: string;
  goalId?: string;
  loadId: string;
  versionId: string;
  runId: string;
  askedOn: string;
  firstSeenAt: string;
  lastSeenAt: string;
  lastCheckedAt: string;
  proof?: { json: string; hash: string; askedOn: string; expiredAt?: string };
};

export type FindingRun = {
  id: string;
  loadId: string;
  versionId: string;
  askedOn: string;
  reason: RunReason;
  status: RunStatus;
  agent?: AgentState;
  agentReason?: string;
  skipped?: string[];
  startedAt: string;
  finishedAt?: string;
  countsJson?: string;
  coverageJson?: string;
  helixRequests?: number;
  usdMicros?: string;
};

export type FindingsCount = {
  kind: FindingKind;
  tab: FindingTab;
  open: string;
  new: string;
};
export type FindingsSummary = {
  ontologyId: string;
  counts?: FindingsCount[];
  running?: boolean;
};

export type FindingsSettings = {
  enabled: boolean;
  agentEnabled: boolean;
  monthlyUsdMicros: string;
  mutedFamilies: FindingFamily[];
  effectiveMonthlyUsdMicros: string;
  spentUsdMicros: string;
  agentAvailable: boolean;
  agentUnavailableReason?: string;
};

export type GoalDirection =
  | "FOUNDRY_GOAL_DIRECTION_INCREASE"
  | "FOUNDRY_GOAL_DIRECTION_DECREASE"
  | "FOUNDRY_GOAL_DIRECTION_HOLD";
export type HuntOutcome =
  | "FOUNDRY_HUNT_OUTCOME_RAN"
  | "FOUNDRY_HUNT_OUTCOME_UNCHANGED"
  | "FOUNDRY_HUNT_OUTCOME_NO_AI"
  | "FOUNDRY_HUNT_OUTCOME_BUDGET"
  | "FOUNDRY_HUNT_OUTCOME_PAUSED";
export type HuntVariantWhy =
  | "FOUNDRY_HUNT_VARIANT_WHY_WIDEN"
  | "FOUNDRY_HUNT_VARIANT_WHY_NARROW"
  | "FOUNDRY_HUNT_VARIANT_WHY_PATH"
  | "FOUNDRY_HUNT_VARIANT_WHY_SYNONYM";
export type HuntCannot =
  | "FOUNDRY_HUNT_CANNOT_NO_SUBJECT_TYPE"
  | "FOUNDRY_HUNT_CANNOT_NO_DECISION_DATA"
  | "FOUNDRY_HUNT_CANNOT_NO_SUCCESS_DATA";

export type HuntSample = { type: string; id: string; name: string };
export type HuntWords = { name: string; role: string; segments: Segment[] };
export type HuntCriterionCount = {
  name: string;
  count: string;
  unfilled?: boolean;
  unread?: boolean;
  samples?: HuntSample[];
};
export type HuntVariant = {
  variant: string;
  baseRev: number;
  why: HuntVariantWhy;
  words: Segment[];
  newSubjects: string;
  samples: HuntSample[];
  criteriaJson: string;
};
export type GoalMetric = {
  queryJson: string;
  pointer: string;
  target?: { value: string; direction: GoalDirection; by?: string };
};
export type GoalHunt = {
  criteriaJson?: string;
  words?: HuntWords[];
  rev: number;
  last?: {
    outcome: HuntOutcome;
    reached?: number;
    of?: number;
    successCoverage?: number;
    at?: string;
  };
  variants?: HuntVariant[];
  nextHuntAt?: string;
};
export type Goal = {
  id: string;
  ontologyId: string;
  text: string;
  metric?: GoalMetric;
  hunt?: GoalHunt;
  archived?: boolean;
  watching?: string;
  createdByUserId: string;
  createdAt: string;
  updatedAt: string;
};
