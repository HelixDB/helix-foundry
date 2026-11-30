import { beforeEach, describe, expect, it, vi } from "vitest";
import { api } from "@/web/api";
import { trackEvent } from "@/web/analytics";
import {
  acceptFinding,
  acknowledgeFinding,
  archiveGoal,
  checkFinding,
  confirmVariant,
  createGoal,
  discoverFindings,
  dismissFinding,
  dismissVariant,
  draftHunt,
  dryRunHunt,
  FindingsParseError,
  findingQueries,
  goalsKey,
  goalQueries,
  listQuery,
  restoreFinding,
  updateGoal,
  updateSettings,
} from "@/web/areas/decisions/api";
import {
  claimEvidence,
  compareText,
  coverageText,
  dayText,
  decisionsLocation,
  emptiness,
  evalOperand,
  findingTags,
  findingTitle,
  fromHistory,
  fromReadAnswer,
  groupFindings,
  huntLastText,
  numberText,
  parseImpact,
  readAtText,
  runNote,
  segmentsText,
  statusLabel,
  tabCounts,
  violationsSummary,
  withTile,
  type Finding,
  type Run,
  dismissParam,
  failureText,
  familyParam,
  kindParam,
  operandRefs,
  parseCheckResponse,
  parseDraft,
  parseDryRun,
  parseFindingResponse,
  parseFindingsPage,
  parseGoalResponse,
  parseGoals,
  parseOperand,
  parseProof,
  parseRestoreResponse,
  parseSettings,
  parseSummary,
  seriesRefs,
  tabOf,
  tabParam,
  type ParseFailure,
  type Parsed,
} from "@/web/areas/decisions/model";
import { decisionsPaths } from "@/web/areas/decisions/paths";
import { decisionsShell } from "@/web/areas/decisions/shell";

// The Decisions area's logic (areas/decisions/model.ts, api.ts, paths.ts):
// every answer of the findings and goals routes is read without trust into
// closed unions, so each branch of a parser has a body that takes it.

vi.mock("@/web/api", async (actual) => ({
  ...(await actual<typeof import("@/web/api")>()),
  api: vi.fn(),
}));
vi.mock("@/web/analytics", () => ({ trackEvent: vi.fn() }));
const lastOpened = vi.hoisted(() => ({ id: "" }));
vi.mock("@/web/areas/ontology/scope", () => ({
  lastOntology: () => lastOpened.id,
}));
const call = vi.mocked(api);
const track = vi.mocked(trackEvent);
beforeEach(() => {
  call.mockReset();
  track.mockReset();
});

// ---------------------------------------------------------------- fixtures

const FP = "f".repeat(64);
const seg = (display: string, evidence = "e1", pointer = "/count") => ({
  value: { display, slot: "n", evidence, pointer },
});
const base = (over: Record<string, unknown> = {}) => ({
  fingerprint: FP,
  kind: "FOUNDRY_FINDING_KIND_INSIGHT",
  family: "FOUNDRY_FINDING_FAMILY_BREAKS",
  tab: "FOUNDRY_FINDING_TAB_HEALTH",
  status: "FOUNDRY_FINDING_STATUS_NEW",
  origin: "FOUNDRY_FINDING_ORIGIN_DETECTOR",
  challenge: "FOUNDRY_FINDING_CHALLENGE_NONE",
  segments: [{ text: "There are " }, seg("412"), { text: " rule breaks." }],
  score: {
    score: 0.5,
    relevance: 1,
    magnitude: 0.5,
    confidence: 1,
    novelty: 1,
  },
  targets: [{ type: "Account", id: "a1", label: "Acme" }],
  loadId: "load_1",
  versionId: "v1",
  runId: "run_1",
  askedOn: "2026-11-01",
  insight: { claims: ["c1"] },
  ...over,
});
const options = [
  { id: "o1", label: "Call them", cost: "an hour" },
  { id: "o2", label: "Do nothing", doNothing: true },
];
const decision = (over: Record<string, unknown> = {}) =>
  base({
    kind: "FOUNDRY_FINDING_KIND_DECISION",
    tab: "FOUNDRY_FINDING_TAB_DECISIONS",
    insight: undefined,
    decision: {
      action: "FOUNDRY_FINDING_ACTION_KIND_CONTACT",
      actionTargets: [{ type: "Account", id: "a1", label: "Acme" }],
      options,
      goalId: "g1",
      restsOn: ["c1"],
      flips: [],
      tradeoff: "It costs time.",
      ...over,
    },
  });
const lead = (over: Record<string, unknown> = {}, top = {}) =>
  base({
    kind: "FOUNDRY_FINDING_KIND_LEAD",
    tab: "FOUNDRY_FINDING_TAB_LEADS",
    family: "FOUNDRY_FINDING_FAMILY_HUNT",
    origin: "FOUNDRY_FINDING_ORIGIN_SEEDED",
    insight: undefined,
    lead: {
      goalId: "g1",
      subject: { type: "Company", id: "co1", label: "Initech" },
      criteriaRev: 2,
      alt: 0,
      match: ["c1"],
      gap: ["c2"],
      success: "c3",
      ...over,
    },
    ...top,
  });
const ok = <T>(p: Parsed<T>): T => {
  if (!p.ok) throw new Error(failureText(p.failure));
  return p.value;
};
const fails = <T>(p: Parsed<T>): ParseFailure => {
  if (p.ok) throw new Error("parsed");
  return p.failure;
};
const finding = (f: unknown) => ok(parseFindingResponse({ finding: f }));
const failure = (f: unknown) => fails(parseFindingResponse({ finding: f }));

// ---------------------------------------------------------------- findings

describe("parseFindingResponse", () => {
  it("reads a value with empty words: a template's slot the data left blank (a lead's gap once it has a success)", () => {
    const f = finding(base({ segments: [{ value: { slot: "gap" } }] }));
    expect(f.base.segments).toEqual([
      { value: "", slot: "gap", evidence: "", pointer: "" },
    ]);
  });

  it("reads an insight with words whose values are chips to evidence", () => {
    const f = finding(base());
    expect(f).toMatchObject({
      kind: "insight",
      claims: ["c1"],
      base: {
        fingerprint: FP,
        family: "breaks",
        tab: "health",
        status: { kind: "new" },
        origin: "detector",
        challenge: "none",
        proof: { kind: "absent" },
        askedOn: "2026-11-01",
      },
    });
    expect(f.base.segments).toEqual([
      { text: "There are " },
      { value: "412", slot: "n", evidence: "e1", pointer: "/count" },
      { text: " rule breaks." },
    ]);
    expect(f.base.targets).toEqual([
      { type: "Account", id: "a1", label: "Acme" },
    ]);
  });

  it("reads a change, with its direction", () => {
    const f = finding(
      base({
        kind: "FOUNDRY_FINDING_KIND_CHANGE",
        insight: undefined,
        change: {
          before: "e1",
          after: "e2",
          dir: "FOUNDRY_FINDING_DIRECTION_DOWN",
          claims: ["c1"],
        },
      }),
    );
    expect(f).toMatchObject({
      kind: "change",
      before: "e1",
      after: "e2",
      dir: "down",
    });
  });

  it("reads a decision: its action, options, rests-on claims, flips and tradeoff", () => {
    const f = finding(
      decision({
        flips: [
          {
            threshold: {
              claim: "c1",
              marginJson: JSON.stringify({
                k: "diff",
                a: { k: "ref", e: "e1", p: "/count" },
                b: { k: "const", name: "target", v: { k: "num", v: "100" } },
              }),
            },
          },
          {
            verified: {
              removalJson: JSON.stringify({
                k: "fact",
                link: "owns",
                subject: { type: "A", id: "1" },
                object: { type: "B", id: "2" },
              }),
              impact: "e3",
              pred: "violation:x",
            },
          },
          {
            verified: {
              removalJson: JSON.stringify({
                k: "unset",
                entity: { type: "A", id: "1" },
                prop: "status",
              }),
              impact: "e4",
              pred: "derived:y",
            },
          },
        ],
      }),
    );
    expect(f.kind === "decision" && f.action).toEqual({
      kind: "contact",
      targets: [{ type: "Account", id: "a1", label: "Acme" }],
    });
    if (f.kind !== "decision") throw new Error("not a decision");
    expect(f.options.map((o) => [o.id, o.doNothing])).toEqual([
      ["o1", false],
      ["o2", true],
    ]);
    expect(f.goalId).toBe("g1");
    expect(f.tradeoff).toBe("It costs time.");
    expect(f.flips.map((x) => x.kind)).toEqual([
      "threshold",
      "verified",
      "verified",
    ]);
    expect(f.flips[1]).toMatchObject({ removal: { k: "fact", link: "owns" } });
    expect(f.flips[2]).toMatchObject({
      removal: { k: "unset", prop: "status" },
    });
  });

  it("reads a decision a partial grantee sees without its flips", () => {
    const f = finding(decision({ flips: undefined }));
    expect(f.kind === "decision" && f.flips).toEqual([]);
  });

  it("reads a lead, with 'Not pursued' when it has no success", () => {
    expect(finding(lead())).toMatchObject({
      kind: "lead",
      goalId: "g1",
      subject: { type: "Company", id: "co1", label: "Initech" },
      criteriaRev: 2,
      alt: 0,
      match: ["c1"],
      gap: ["c2"],
      success: "c3",
    });
    expect(finding(lead({ success: undefined }))).toMatchObject({
      kind: "lead",
      success: undefined,
    });
  });

  it("reads an emerging finding with its day and loads", () => {
    expect(
      finding(
        base({
          kind: "FOUNDRY_FINDING_KIND_EMERGING",
          insight: undefined,
          emerging: {
            claims: ["c1"],
            since: "2026-09-01",
            loads: 4,
            dir: "FOUNDRY_FINDING_DIRECTION_UP",
          },
        }),
      ),
    ).toMatchObject({
      kind: "emerging",
      since: "2026-09-01",
      loads: 4,
      dir: "up",
    });
  });

  it("reads a score left out, or a part of it null, as zeros", () => {
    const none = finding(base({ score: undefined }));
    expect(none.base.score).toEqual({
      score: 0,
      relevance: 0,
      magnitude: 0,
      confidence: 0,
      novelty: 0,
    });
    expect(
      finding(base({ score: { score: 0.4, novelty: null } })).base.score,
    ).toMatchObject({ score: 0.4, novelty: 0, relevance: 0 });
  });

  it("keeps an injected name as text, never interpreting it", () => {
    const evil = "<img src=x onerror=alert(1)> ![x](http://e.test) {{slot}}";
    const f = finding(
      lead(
        { subject: { type: "Company", id: "co1", label: evil } },
        { segments: [{ text: evil }, seg(evil)] },
      ),
    );
    expect(f.kind === "lead" && f.subject.label).toBe(evil);
    expect(f.base.segments[0]).toEqual({ text: evil });
    expect(f.base.segments[1]).toMatchObject({ value: evil });
  });

  it("counts every status, carrying what only that status has", () => {
    expect(
      finding(base({ status: "FOUNDRY_FINDING_STATUS_ACKNOWLEDGED" })).base
        .status,
    ).toEqual({ kind: "acknowledged" });
    expect(finding(decision()).base.status).toEqual({ kind: "new" });
    const accepted = finding({
      ...decision(),
      status: "FOUNDRY_FINDING_STATUS_ACCEPTED",
      accepted: {
        optionId: "o1",
        proofHash: "h",
        byUserId: "u1",
        at: "2026-11-02T10:00:00Z",
      },
    });
    expect(accepted.base.status).toEqual({
      kind: "accepted",
      optionId: "o1",
      proofHash: "h",
      byUserId: "u1",
      at: "2026-11-02T10:00:00Z",
    });
    expect(
      finding(base({ status: "FOUNDRY_FINDING_STATUS_DISMISSED" })).base.status,
    ).toEqual({ kind: "dismissed", reason: undefined });
    expect(
      finding(
        lead(
          {},
          {
            status: "FOUNDRY_FINDING_STATUS_DISMISSED",
            dismissReason: "FOUNDRY_DISMISS_REASON_ALREADY_HANDLED",
          },
        ),
      ).base.status,
    ).toEqual({ kind: "dismissed", reason: "already_handled" });
    expect(
      finding(
        base({
          status: "FOUNDRY_FINDING_STATUS_STALE",
          stale: {
            reason: "FOUNDRY_FINDING_STALE_REASON_DATA_CHANGED",
            detail: { claim: "Rule breaks fell", before: "412", after: "12" },
            was: "FOUNDRY_FINDING_STATUS_ACCEPTED",
            at: "2026-11-03T00:00:00Z",
          },
        }),
      ).base.status,
    ).toEqual({
      kind: "stale",
      reason: "data_changed",
      detail: { claim: "Rule breaks fell", before: "412", after: "12" },
      was: "accepted",
      at: "2026-11-03T00:00:00Z",
    });
  });

  it("reads a proof as absent, present or expired", () => {
    expect(finding(base()).base.proof).toEqual({ kind: "absent" });
    expect(
      finding(base({ proof: { json: "{}", hash: "h", askedOn: "2026-11-01" } }))
        .base.proof,
    ).toEqual({
      kind: "present",
      json: "{}",
      hash: "h",
      askedOn: "2026-11-01",
    });
    expect(
      finding(
        base({
          proof: {
            json: "{}",
            hash: "h",
            askedOn: "2026-11-01",
            expiredAt: "2026-12-01T00:00:00Z",
          },
        }),
      ).base.proof,
    ).toEqual({
      kind: "expired",
      json: "{}",
      hash: "h",
      askedOn: "2026-11-01",
      expiredAt: "2026-12-01T00:00:00Z",
    });
    // An expired proof may have lost everything but its time.
    expect(
      finding(base({ proof: { expiredAt: "2026-12-01T00:00:00Z" } })).base
        .proof,
    ).toMatchObject({ kind: "expired", json: "", hash: "" });
  });

  it.each([
    ["not an object", "x", "not_an_object", "finding"],
    [
      "a body that isn't its kind's",
      base({
        insight: undefined,
        change: {
          before: "a",
          after: "b",
          dir: "FOUNDRY_FINDING_DIRECTION_UP",
        },
      }),
      "invalid",
      "finding.insight",
    ],
    [
      "two bodies",
      base({
        change: {
          before: "a",
          after: "b",
          dir: "FOUNDRY_FINDING_DIRECTION_UP",
        },
      }),
      "invalid",
      "finding.insight",
    ],
    ["no body", base({ insight: undefined }), "invalid", "finding.insight"],
    [
      "no fingerprint",
      base({ fingerprint: "" }),
      "missing",
      "finding.fingerprint",
    ],
    [
      "an unknown kind",
      base({ kind: "FOUNDRY_FINDING_KIND_RUMOUR" }),
      "unknown_value",
      "finding.kind",
    ],
    [
      "an unspecified kind",
      base({ kind: "FOUNDRY_FINDING_KIND_UNSPECIFIED" }),
      "unknown_value",
      "finding.kind",
    ],
    ["no kind", base({ kind: undefined }), "missing", "finding.kind"],
    [
      "an unknown family",
      base({ family: "FOUNDRY_FINDING_FAMILY_MAGIC" }),
      "unknown_value",
      "finding.family",
    ],
    [
      "an unknown tab",
      base({ tab: "FOUNDRY_FINDING_TAB_ALL" }),
      "unknown_value",
      "finding.tab",
    ],
    [
      "an unknown origin",
      base({ origin: "FOUNDRY_FINDING_ORIGIN_OTHER" }),
      "unknown_value",
      "finding.origin",
    ],
    [
      "an unknown challenge",
      base({ challenge: "FOUNDRY_FINDING_CHALLENGE_LOST" }),
      "unknown_value",
      "finding.challenge",
    ],
    [
      "an unknown status",
      base({ status: "FOUNDRY_FINDING_STATUS_GONE" }),
      "unknown_value",
      "finding.status",
    ],
    [
      "a score out of range",
      base({ score: { score: 2 } }),
      "invalid",
      "finding.score.score",
    ],
    [
      "a segment that is both",
      base({ segments: [{ text: "a", value: { display: "1" } }] }),
      "invalid",
      "finding.segments[0]",
    ],
    [
      "a segment that is neither",
      base({ segments: [{}] }),
      "invalid",
      "finding.segments[0]",
    ],
    [
      "a value whose words aren't a string",
      base({ segments: [{ value: { slot: "n", display: 4 } }] }),
      "wrong_type",
      "finding.segments[0].value.display",
    ],
    [
      "text that isn't a string",
      base({ segments: [{ text: 4 }] }),
      "wrong_type",
      "finding.segments[0].text",
    ],
    [
      "segments that aren't a list",
      base({ segments: "x" }),
      "wrong_type",
      "finding.segments",
    ],
    [
      "a target with no id",
      base({ targets: [{ type: "A", label: "x" }] }),
      "missing",
      "finding.targets[0].id",
    ],
    [
      "a time that isn't one",
      base({ lastSeenAt: "yesterday" }),
      "invalid",
      "finding.lastSeenAt",
    ],
    [
      "a day that isn't one",
      base({ askedOn: "2026-1-1" }),
      "invalid",
      "finding.askedOn",
    ],
    [
      "a flag that isn't one",
      base({
        proof: { json: "{}", hash: "h", askedOn: "2026-11-01", expiredAt: 3 },
      }),
      "wrong_type",
      "finding.proof.expiredAt",
    ],
    [
      "a proof with no json",
      base({ proof: { hash: "h", askedOn: "2026-11-01" } }),
      "missing",
      "finding.proof.json",
    ],
    [
      "a proof with no hash",
      base({ proof: { json: "{}", askedOn: "2026-11-01" } }),
      "missing",
      "finding.proof.hash",
    ],
    [
      "a proof with no day",
      base({ proof: { json: "{}", hash: "h" } }),
      "missing",
      "finding.proof.askedOn",
    ],
    [
      "an accepted status with no acceptance",
      base({ status: "FOUNDRY_FINDING_STATUS_ACCEPTED" }),
      "not_an_object",
      "finding.accepted",
    ],
    [
      "an acceptance with no option",
      base({ status: "FOUNDRY_FINDING_STATUS_ACCEPTED", accepted: {} }),
      "missing",
      "finding.accepted.optionId",
    ],
    [
      "a stale status with no reason",
      base({
        status: "FOUNDRY_FINDING_STATUS_STALE",
        stale: { was: "FOUNDRY_FINDING_STATUS_NEW" },
      }),
      "missing",
      "finding.stale.reason",
    ],
    [
      "an unknown stale reason",
      base({
        status: "FOUNDRY_FINDING_STATUS_STALE",
        stale: {
          reason: "FOUNDRY_FINDING_STALE_REASON_BORED",
          was: "FOUNDRY_FINDING_STATUS_NEW",
        },
      }),
      "unknown_value",
      "finding.stale.reason",
    ],
    [
      "a stale finding that was dismissed",
      base({
        status: "FOUNDRY_FINDING_STATUS_STALE",
        stale: {
          reason: "FOUNDRY_FINDING_STALE_REASON_ACTED",
          was: "FOUNDRY_FINDING_STATUS_DISMISSED",
        },
      }),
      "unknown_value",
      "finding.stale.was",
    ],
    [
      "stale details that aren't text",
      base({
        status: "FOUNDRY_FINDING_STATUS_STALE",
        stale: {
          reason: "FOUNDRY_FINDING_STALE_REASON_ACTED",
          was: "FOUNDRY_FINDING_STATUS_NEW",
          detail: { a: 1 },
        },
      }),
      "wrong_type",
      "finding.stale.detail.a",
    ],
    [
      "a dismissed lead with no reason",
      lead({}, { status: "FOUNDRY_FINDING_STATUS_DISMISSED" }),
      "missing",
      "finding.dismissReason",
    ],
    [
      "an unknown dismissal reason",
      lead(
        {},
        {
          status: "FOUNDRY_FINDING_STATUS_DISMISSED",
          dismissReason: "FOUNDRY_DISMISS_REASON_BORED",
        },
      ),
      "unknown_value",
      "finding.dismissReason",
    ],
    [
      "a change with no direction",
      base({
        kind: "FOUNDRY_FINDING_KIND_CHANGE",
        insight: undefined,
        change: { before: "a", after: "b" },
      }),
      "missing",
      "finding.change.dir",
    ],
    [
      "a change with no evidence",
      base({
        kind: "FOUNDRY_FINDING_KIND_CHANGE",
        insight: undefined,
        change: { dir: "FOUNDRY_FINDING_DIRECTION_UP" },
      }),
      "missing",
      "finding.change.before",
    ],
    [
      "one option",
      decision({ options: [options[1]] }),
      "invalid",
      "finding.decision.options",
    ],
    [
      "five options",
      decision({
        options: [...options, { id: "o3" }, { id: "o4" }, { id: "o5" }],
      }),
      "invalid",
      "finding.decision.options",
    ],
    [
      "no do-nothing option",
      decision({ options: [options[0], { id: "o3" }] }),
      "invalid",
      "finding.decision.options",
    ],
    [
      "two do-nothing options",
      decision({ options: [options[1], { id: "o3", doNothing: true }] }),
      "invalid",
      "finding.decision.options",
    ],
    [
      "options sharing an id",
      decision({ options: [options[0], { id: "o1", doNothing: true }] }),
      "invalid",
      "finding.decision.options",
    ],
    [
      "no claims it rests on",
      decision({ restsOn: [] }),
      "missing",
      "finding.decision.restsOn",
    ],
    ["no goal", decision({ goalId: "" }), "missing", "finding.decision.goalId"],
    [
      "an unknown action",
      decision({ action: "FOUNDRY_FINDING_ACTION_KIND_DANCE" }),
      "unknown_value",
      "finding.decision.action",
    ],
    [
      "a flip that is neither kind",
      decision({ flips: [{}] }),
      "invalid",
      "finding.decision.flips[0]",
    ],
    [
      "a flip that is both",
      decision({
        flips: [
          {
            threshold: { claim: "c", marginJson: "{}" },
            verified: { removalJson: "{}" },
          },
        ],
      }),
      "invalid",
      "finding.decision.flips[0]",
    ],
    [
      "a margin that isn't JSON",
      decision({ flips: [{ threshold: { claim: "c", marginJson: "{" } }] }),
      "invalid",
      "finding.decision.flips[0].threshold.marginJson",
    ],
    [
      "a margin of an unknown operand",
      decision({
        flips: [{ threshold: { claim: "c", marginJson: '{"k":"magic"}' } }],
      }),
      "unknown_value",
      "finding.decision.flips[0].threshold.marginJson.k",
    ],
    [
      "a removal that isn't JSON",
      decision({
        flips: [{ verified: { removalJson: "x", impact: "e", pred: "p" } }],
      }),
      "invalid",
      "finding.decision.flips[0].verified.removalJson",
    ],
    [
      "an unknown removal",
      decision({
        flips: [
          { verified: { removalJson: '{"k":"burn"}', impact: "e", pred: "p" } },
        ],
      }),
      "unknown_value",
      "finding.decision.flips[0].verified.removalJson.k",
    ],
    [
      "a verified flip with no impact",
      decision({
        flips: [
          {
            verified: {
              removalJson:
                '{"k":"unset","entity":{"type":"A","id":"1"},"prop":"p"}',
              pred: "p",
            },
          },
        ],
      }),
      "missing",
      "finding.decision.flips[0].verified.impact",
    ],
    ["a lead with no gap", lead({ gap: [] }), "invalid", "finding.lead"],
    [
      "a lead with no match",
      lead({ match: undefined }),
      "invalid",
      "finding.lead",
    ],
    [
      "a lead with no subject",
      lead({ subject: undefined }),
      "not_an_object",
      "finding.lead.subject",
    ],
    [
      "a lead revision that isn't a count",
      lead({ criteriaRev: -1 }),
      "wrong_type",
      "finding.lead.criteriaRev",
    ],
    [
      "an emerging finding with no day",
      base({
        kind: "FOUNDRY_FINDING_KIND_EMERGING",
        insight: undefined,
        emerging: { loads: 1, dir: "FOUNDRY_FINDING_DIRECTION_UP" },
      }),
      "missing",
      "finding.emerging.since",
    ],
  ])("refuses %s", (_name, body, why, path) => {
    const f = failure(body);
    expect(f.why).toBe(why);
    expect(f.path).toBe(path);
    expect(failureText(f)).toContain(path);
  });

  it("refuses an answer that is no object, or has no finding", () => {
    expect(fails(parseFindingResponse(null)).why).toBe("not_an_object");
    expect(fails(parseFindingResponse({})).path).toBe("finding");
  });
  it("lets an error that is not a parse failure through", () => {
    const boom = new TypeError("boom");
    expect(() =>
      parseFindingResponse({
        get finding(): never {
          throw boom;
        },
      }),
    ).toThrow(boom);
  });
});

describe("parseRestoreResponse", () => {
  it("answers no finding for a restored lead, which its pass finds again", () => {
    expect(ok(parseRestoreResponse({}))).toBeUndefined();
    expect(ok(parseRestoreResponse(undefined))).toBeUndefined();
    expect(ok(parseRestoreResponse({ finding: base() }))).toMatchObject({
      kind: "insight",
    });
    expect(fails(parseRestoreResponse({ finding: { kind: 1 } })).why).toBe(
      "unknown_value",
    );
  });
});

describe("parseCheckResponse", () => {
  it("reads whether every claim holds and what moved", () => {
    const c = ok(
      parseCheckResponse({
        finding: base(),
        holds: false,
        changes: [
          { text: "Rule breaks fell from " },
          seg("412"),
          { text: " to 12." },
        ],
      }),
    );
    expect(c.holds).toBe(false);
    expect(c.changes).toHaveLength(3);
    expect(ok(parseCheckResponse({ finding: base() }))).toMatchObject({
      holds: false,
      changes: [],
    });
  });
  it("refuses one with no finding or a bad change", () => {
    expect(fails(parseCheckResponse({ holds: true })).path).toBe("finding");
    expect(
      fails(parseCheckResponse({ finding: base(), changes: [5] })).path,
    ).toBe("changes[0]");
    // A top-level field has no path before it.
    expect(
      fails(parseCheckResponse({ finding: base(), holds: "yes" })).path,
    ).toBe("holds");
  });
});

// ---------------------------------------------------------------- proofs

const evidence = (id: string, over: Record<string, unknown> = {}) => ({
  id,
  read: { query: { start: { type: "Account" }, return: { count: {} } } },
  at: {
    k: "live",
    load: "load_1",
    version: "v1",
    state_load: "load_1",
    rev: 1,
    asked_on: 20_000,
  },
  answer: { kind: "query", result: { kind: "count", count: 412 } },
  resolved: { "/result/count": { k: "num", v: "412" } },
  hash: "h",
  unfilled: false,
  ...over,
});
const proofJson = (over: Record<string, unknown> = {}) =>
  JSON.stringify({
    evidence: [evidence("e1"), evidence("e2")],
    claims: [
      { id: "c1", claim: { k: "non_empty", e: "e1" } },
      {
        id: "c2",
        claim: {
          k: "compare",
          l: { k: "ref", e: "e1", p: "/result/count" },
          op: ">",
          r: { k: "const", name: "n", v: { k: "num", v: "0" } },
        },
      },
    ],
    why: [{ claim: "c1", evidence: "e2" }],
    provenance: ["e2"],
    text: { template: "insight.v1", slots: {} },
    ...over,
  });

describe("parseProof", () => {
  it("reads evidence, claims, why chains, provenance and the template", () => {
    const p = ok(parseProof(proofJson(), false));
    expect(p.evidence.map((e) => e.id)).toEqual(["e1", "e2"]);
    expect(p.evidence[0]).toMatchObject({
      at: {
        k: "live",
        loadId: "load_1",
        versionId: "v1",
        askedOn: dayText(20_000),
      },
      hash: "h",
      unfilled: false,
    });
    expect(p.evidence[0]!.resolved.get("/result/count")).toEqual({
      k: "num",
      v: "412",
    });
    expect(p.claims).toEqual([
      { id: "c1", kind: "non_empty", refs: ["e1"] },
      {
        id: "c2",
        kind: "compare",
        op: ">",
        l: { k: "ref", e: "e1", p: "/result/count" },
        r: { k: "const", name: "n", v: { k: "num", v: "0" } },
        refs: ["e1"],
      },
    ]);
    expect(p.why).toEqual([{ claim: "c1", evidence: "e2" }]);
    expect(p.provenance).toEqual(["e2"]);
    expect(p.template).toBe("insight.v1");
  });

  it("reads recorded and history reads, periods and labels", () => {
    const p = ok(
      parseProof(
        proofJson({
          evidence: [
            evidence("e1", {
              at: {
                k: "recorded",
                load: "l0",
                version: "v0",
                state_load: "l0",
                rev: 1,
                asked_on: 19_000,
              },
            }),
            evidence("e2", {
              at: { k: "history", series: "s1", from: 19_000, to: 19_030 },
              resolved: {
                "/a": { k: "period", start: 19_000, end: 19_030 },
                "/b": { k: "label", v: "<b>x</b>" },
              },
            }),
          ],
        }),
        false,
      ),
    );
    expect(p.evidence[0]!.at).toMatchObject({
      k: "recorded",
      askedOn: dayText(19_000),
    });
    expect(p.evidence[1]!.at).toEqual({
      k: "history",
      series: "s1",
      from: dayText(19_000),
      to: dayText(19_030),
    });
    expect(p.evidence[1]!.resolved.get("/a")).toEqual({
      k: "period",
      start: dayText(19_000),
      end: dayText(19_030),
    });
    expect(p.evidence[1]!.resolved.get("/b")).toEqual({
      k: "label",
      v: "<b>x</b>",
    });
  });

  it("reads every claim kind, taking the evidence each reads", () => {
    const r = (e: string) => ({ k: "ref", e, p: "/n" });
    const claims = [
      { id: "a", claim: { k: "holds", e: "e1" } },
      {
        id: "b",
        claim: {
          k: "ranked",
          e: "e1",
          entity: { type: "A", id: "1" },
          within: 3,
        },
      },
      {
        id: "c",
        claim: {
          k: "min_support",
          n: r("e1"),
          at_least: { k: "const", name: "k", v: { k: "num", v: "30" } },
        },
      },
      {
        id: "d",
        claim: {
          k: "z",
          ops: [r("e1"), r("e1"), r("e1"), r("e2"), r("e2"), r("e2"), r("e2")],
        },
      },
      {
        id: "e",
        claim: { k: "count_z", ops: [r("e1"), r("e1"), r("e1"), r("e1")] },
      },
      {
        id: "f",
        claim: {
          k: "two_prop",
          ops: [r("e1"), r("e1"), r("e1"), r("e1"), r("e1"), r("e1")],
        },
      },
      {
        id: "g",
        claim: {
          k: "outlier",
          e: "e1",
          group: 2,
          ops: [r("e2"), r("e2"), r("e2")],
        },
      },
      {
        id: "h",
        claim: {
          k: "trend",
          series: {
            k: "share",
            part: {
              k: "answer",
              e: "e1",
              p: "/n",
              bulk: { values: "e2", count: "e2" },
            },
            total: { k: "history", e: "e2" },
          },
          test: { k: "step" },
          dir: "up",
          alpha: { k: "const", name: "a", v: null },
          since: null,
        },
      },
    ];
    const p = ok(parseProof(proofJson({ claims, why: [] }), false));
    expect(p.claims.map((c) => [c.id, c.kind, c.refs])).toEqual([
      ["a", "holds", ["e1"]],
      ["b", "ranked", ["e1"]],
      ["c", "min_support", ["e1"]],
      ["d", "z", ["e1", "e1", "e1", "e2", "e2", "e2", "e2"]],
      ["e", "count_z", ["e1", "e1", "e1", "e1"]],
      ["f", "two_prop", ["e1", "e1", "e1", "e1", "e1", "e1"]],
      ["g", "outlier", ["e1", "e2", "e2", "e2"]],
      ["h", "trend", ["e1", "e2", "e2", "e2"]],
    ]);
  });

  it("reads evidence that resolved nothing as holding no values", () => {
    const p = ok(
      parseProof(
        proofJson({
          evidence: [evidence("e1", { resolved: undefined }), evidence("e2")],
        }),
        false,
      ),
    );
    expect(p.evidence[0]!.resolved.size).toBe(0);
  });

  it("reads a proof whose answers were stripped only as expired", () => {
    const stripped = proofJson({
      evidence: [
        evidence("e1", { answer: null }),
        evidence("e2", { answer: undefined }),
      ],
    });
    expect(
      ok(parseProof(stripped, true)).evidence.map((e) => e.answer),
    ).toEqual([undefined, undefined]);
    expect(fails(parseProof(stripped, false))).toMatchObject({
      why: "missing",
      path: "proof.evidence[0].answer",
    });
  });

  it.each([
    ["JSON that isn't", "{", "invalid", "proof"],
    ["a list", "[]", "not_an_object", "proof"],
    [
      "evidence twice",
      proofJson({ evidence: [evidence("e1"), evidence("e1")] }),
      "invalid",
      "proof.evidence",
    ],
    [
      "evidence with no id",
      proofJson({ evidence: [evidence("")] }),
      "missing",
      "proof.evidence[0].id",
    ],
    [
      "a read that isn't an object",
      proofJson({ evidence: [evidence("e1", { read: [] }), evidence("e2")] }),
      "not_an_object",
      "proof.evidence[0].read",
    ],
    [
      "an unknown read kind",
      proofJson({
        evidence: [evidence("e1", { at: { k: "dream" } }), evidence("e2")],
      }),
      "unknown_value",
      "proof.evidence[0].at.k",
    ],
    [
      "a day that isn't a number",
      proofJson({
        evidence: [
          evidence("e1", {
            at: { k: "history", series: "s", from: "x", to: 1 },
          }),
          evidence("e2"),
        ],
      }),
      "wrong_type",
      "proof.evidence[0].at.from",
    ],
    [
      "a day out of range",
      proofJson({
        evidence: [
          evidence("e1", {
            at: { k: "history", series: "s", from: 99_999_999, to: 1 },
          }),
          evidence("e2"),
        ],
      }),
      "invalid",
      "day",
    ],
    [
      "a value of an unknown kind",
      proofJson({
        evidence: [
          evidence("e1", { resolved: { "/n": { k: "blob" } } }),
          evidence("e2"),
        ],
      }),
      "unknown_value",
      "proof.evidence[0].resolved./n.k",
    ],
    [
      "a number that isn't a decimal",
      proofJson({
        evidence: [
          evidence("e1", { resolved: { "/n": { k: "num", v: "1e9" } } }),
          evidence("e2"),
        ],
      }),
      "invalid",
      "proof.evidence[0].resolved./n.v",
    ],
    [
      "a claim twice",
      proofJson({
        claims: [
          { id: "c", claim: { k: "holds", e: "e1" } },
          { id: "c", claim: { k: "holds", e: "e1" } },
        ],
      }),
      "invalid",
      "proof.claims",
    ],
    [
      "a claim reading evidence the proof lacks",
      proofJson({ claims: [{ id: "c", claim: { k: "holds", e: "e9" } }] }),
      "invalid",
      "proof.claims",
    ],
    [
      "an unknown claim",
      proofJson({ claims: [{ id: "c", claim: { k: "vibes" } }] }),
      "unknown_value",
      "proof.claims[0].claim.k",
    ],
    [
      "a comparison that isn't one",
      proofJson({
        claims: [
          {
            id: "c",
            claim: {
              k: "compare",
              l: { k: "ref", e: "e1", p: "/n" },
              op: "~",
              r: { k: "ref", e: "e1", p: "/n" },
            },
          },
        ],
      }),
      "unknown_value",
      "proof.claims[0].claim.op",
    ],
    [
      "a why chain naming what is missing",
      proofJson({ why: [{ claim: "c1", evidence: "e9" }] }),
      "invalid",
      "proof.why[0]",
    ],
    [
      "four provenance reads",
      proofJson({ provenance: ["e1", "e1", "e1", "e1"] }),
      "invalid",
      "proof.provenance",
    ],
    [
      "provenance of unknown evidence",
      proofJson({ provenance: ["e9"] }),
      "invalid",
      "proof.provenance",
    ],
    [
      "text with no template",
      proofJson({ text: {} }),
      "missing",
      "proof.text.template",
    ],
    [
      "a series of an unknown kind",
      proofJson({
        claims: [
          {
            id: "c",
            claim: {
              k: "trend",
              series: { k: "ghost" },
              test: { k: "step" },
              dir: "up",
              alpha: null,
            },
          },
        ],
      }),
      "unknown_value",
      "proof.claims[0].claim.series.k",
    ],
  ])("refuses %s", (_name, json, why, path) => {
    expect(fails(parseProof(json, false))).toMatchObject({ why, path });
  });
});

describe("parseOperand", () => {
  const ref = { k: "ref", e: "e1", p: "/n" };
  it("reads every operand kind", () => {
    const tree = {
      k: "ratio",
      a: { k: "diff", a: ref, b: { k: "abs", a: { k: "sqrt", a: ref } } },
      b: {
        k: "sum",
        of: [
          { k: "mul", a: ref, b: ref },
          { k: "max", a: ref, b: { k: "days", a: ref, b: ref } },
          { k: "rel", a: ref, b: ref },
          { k: "extrapolate", of: [ref] },
          { k: "dispersion", of: [ref] },
          { k: "latest", of: [{ e: "e2", p: "/rows/0/cells/1" }] },
          { k: "const", name: "p", v: { k: "period", start: 1, end: 2 } },
          { k: "const", name: "l", v: { k: "label", v: "x" } },
          {
            k: "long_stat",
            series: { k: "history", e: "e3" },
            cadence: 0,
            stat: 1,
          },
          {
            k: "project",
            series: { k: "answer", e: "e4", p: "/n", bulk: null },
            at: 19_000,
          },
          {
            k: "points",
            series: {
              k: "share",
              part: { k: "history", e: "e5" },
              total: { k: "history", e: "e6" },
            },
          },
          { k: "hist_stat", e: "e7", since: null, stat: 2 },
        ],
      },
    };
    const o = ok(parseOperand(JSON.stringify(tree)));
    expect(operandRefs(o).sort()).toEqual(
      [
        "e1",
        "e1",
        "e1",
        "e1",
        "e1",
        "e1",
        "e1",
        "e1",
        "e1",
        "e1",
        "e1",
        "e2",
        "e3",
        "e4",
        "e5",
        "e6",
        "e7",
      ].sort(),
    );
    expect(
      seriesRefs({
        k: "answer",
        e: "a",
        p: "/x",
        bulk: { values: "b", count: "c" },
      }),
    ).toEqual(["a", "b", "c"]);
  });
  it("refuses an unknown kind, a missing operand, a deep tree and bad JSON", () => {
    expect(fails(parseOperand('{"k":"fold"}')).why).toBe("unknown_value");
    expect(
      fails(parseOperand('{"k":"ratio","a":{"k":"ref","e":"e1","p":"/n"}}'))
        .why,
    ).toBe("not_an_object");
    expect(fails(parseOperand('{"k":"ref","e":"e1"}')).path).toBe("margin.p");
    expect(fails(parseOperand("not json")).why).toBe("invalid");
    let deep: unknown = ref;
    for (let i = 0; i < 30; i++) deep = { k: "abs", a: deep };
    expect(fails(parseOperand(JSON.stringify(deep))).detail).toContain("deep");
    let series: unknown = { k: "history", e: "e1" };
    for (let i = 0; i < 6; i++)
      series = { k: "share", part: series, total: { k: "history", e: "e2" } };
    expect(
      fails(parseOperand(JSON.stringify({ k: "points", series }))).detail,
    ).toContain("deep");
  });
});

describe("dayText", () => {
  it("writes a day number as YYYY-MM-DD", () => {
    expect(dayText(0)).toBe("1970-01-01");
    expect(dayText(20_000)).toBe("2024-10-04");
  });
});

// ---------------------------------------------------------------- lists

const run = (over: Record<string, unknown> = {}) => ({
  id: "run_1",
  loadId: "load_1",
  versionId: "v1",
  askedOn: "2026-11-01",
  reason: "FOUNDRY_FINDING_RUN_REASON_FULL",
  status: "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED",
  agent: "FOUNDRY_FINDING_AGENT_STATE_PAUSED",
  agentReason: "No AI provider",
  skipped: ["too_broad", "budget"],
  startedAt: "2026-11-01T01:00:00Z",
  finishedAt: "2026-11-01T01:05:00Z",
  ...over,
});

describe("parseFindingsPage", () => {
  it("reads findings, the next page, the latest run and the switch", () => {
    const page = ok(
      parseFindingsPage({
        findings: [base(), lead()],
        nextPageToken: "t",
        latestRun: run({
          countsJson: '{"measured":12}',
          coverageJson: '{"skipped":{"too_broad":2}}',
          helixRequests: 40,
          usdMicros: "1500",
        }),
        enabled: true,
      }),
    );
    expect(page.findings.map((f) => f.kind)).toEqual(["insight", "lead"]);
    expect(page.nextPageToken).toBe("t");
    expect(page.enabled).toBe(true);
    expect(page.latestRun).toMatchObject({
      status: "published",
      agent: "paused",
      reason: "full",
      agentReason: "No AI provider",
      skipped: ["too_broad", "budget"],
      counts: { measured: 12 },
      coverage: { skipped: { too_broad: 2 } },
      helixRequests: 40,
      usdMicros: 1500,
    });
  });
  it("reads an empty page, a run for a partial grantee (no counts) and every state", () => {
    expect(ok(parseFindingsPage({}))).toEqual({
      findings: [],
      nextPageToken: "",
      latestRun: undefined,
      enabled: false,
    });
    const r = ok(parseFindingsPage({ latestRun: run() })).latestRun!;
    expect(r.counts).toBeUndefined();
    expect(r.coverage).toBeUndefined();
    for (const [name, state] of [
      ["RUNNING", "running"],
      ["INCOMPLETE", "incomplete"],
      ["PAUSED", "paused"],
      ["DEFERRED", "deferred"],
      ["FAILED", "failed"],
      ["STALE", "stale"],
    ] as const)
      expect(
        ok(
          parseFindingsPage({
            latestRun: run({ status: `FOUNDRY_FINDING_RUN_STATUS_${name}` }),
          }),
        ).latestRun!.status,
      ).toBe(state);
    for (const [name, state] of [
      ["RAN", "ran"],
      ["SKIPPED", "skipped"],
    ] as const)
      expect(
        ok(
          parseFindingsPage({
            latestRun: run({ agent: `FOUNDRY_FINDING_AGENT_STATE_${name}` }),
          }),
        ).latestRun!.agent,
      ).toBe(state);
    for (const reason of ["MANUAL", "HUNT", "RECHECK"])
      expect(
        ok(
          parseFindingsPage({
            latestRun: run({ reason: `FOUNDRY_FINDING_RUN_REASON_${reason}` }),
          }),
        ).latestRun!.reason,
      ).toBe(reason.toLowerCase());
  });
  it.each([
    [
      "a finding that doesn't parse",
      { findings: [{ kind: "x" }] },
      "unknown_value",
      "findings[0].kind",
    ],
    ["a switch that isn't one", { enabled: "yes" }, "wrong_type", "enabled"],
    [
      "an unknown run status",
      { latestRun: run({ status: "FOUNDRY_FINDING_RUN_STATUS_LOST" }) },
      "unknown_value",
      "latestRun.status",
    ],
    [
      "an unspecified run status",
      { latestRun: run({ status: "FOUNDRY_FINDING_RUN_STATUS_UNSPECIFIED" }) },
      "unknown_value",
      "latestRun.status",
    ],
    [
      "an unknown agent state",
      { latestRun: run({ agent: "FOUNDRY_FINDING_AGENT_STATE_DREAMING" }) },
      "unknown_value",
      "latestRun.agent",
    ],
    [
      "an unknown skip code",
      { latestRun: run({ skipped: ["lazy"] }) },
      "unknown_value",
      "latestRun.skipped[0]",
    ],
    [
      "an unknown skip code in the coverage",
      { latestRun: run({ coverageJson: '{"skipped":{"lazy":1}}' }) },
      "unknown_value",
      "latestRun.coverageJson.skipped",
    ],
    [
      "a skip count that isn't one",
      { latestRun: run({ coverageJson: '{"skipped":{"budget":-1}}' }) },
      "wrong_type",
      "latestRun.coverageJson.skipped.budget",
    ],
    [
      "counts that aren't numbers",
      { latestRun: run({ countsJson: '{"measured":"many"}' }) },
      "wrong_type",
      "latestRun.countsJson.measured",
    ],
    [
      "counts that aren't an object",
      { latestRun: run({ countsJson: "[1]" }) },
      "not_an_object",
      "latestRun.countsJson",
    ],
    [
      "counts that aren't JSON",
      { latestRun: run({ countsJson: "{" }) },
      "invalid",
      "latestRun.countsJson",
    ],
    [
      "a run with no id",
      { latestRun: run({ id: "" }) },
      "missing",
      "latestRun.id",
    ],
  ])("refuses %s", (_n, body, why, path) => {
    expect(fails(parseFindingsPage(body))).toMatchObject({ why, path });
  });
});

describe("parseSummary", () => {
  it("reads the open findings and how many are new, with int64 strings", () => {
    expect(
      ok(
        parseSummary({
          ontologies: [
            {
              ontologyId: "o1",
              counts: [
                {
                  kind: "FOUNDRY_FINDING_KIND_LEAD",
                  tab: "FOUNDRY_FINDING_TAB_LEADS",
                  open: "7",
                  new: "3",
                },
                {
                  kind: "FOUNDRY_FINDING_KIND_INSIGHT",
                  tab: "FOUNDRY_FINDING_TAB_HEALTH",
                  open: 2,
                },
              ],
              running: true,
            },
            { ontologyId: "o2" },
          ],
        }),
      ),
    ).toEqual([
      {
        ontologyId: "o1",
        counts: [
          { kind: "lead", tab: "leads", open: 7, new: 3 },
          { kind: "insight", tab: "health", open: 2, new: 0 },
        ],
        running: true,
      },
      { ontologyId: "o2", counts: [], running: false },
    ]);
    expect(ok(parseSummary({}))).toEqual([]);
  });
  it("refuses more new than open, a bad count, an unknown kind", () => {
    const one = (c: unknown) =>
      parseSummary({ ontologies: [{ ontologyId: "o", counts: [c] }] });
    const c = {
      kind: "FOUNDRY_FINDING_KIND_LEAD",
      tab: "FOUNDRY_FINDING_TAB_LEADS",
    };
    expect(fails(one({ ...c, open: "1", new: "2" })).why).toBe("invalid");
    expect(fails(one({ ...c, open: "x" })).why).toBe("wrong_type");
    expect(fails(one({ ...c, open: 1.5 })).why).toBe("wrong_type");
    expect(fails(one({ ...c, kind: "k", open: 1 })).path).toBe(
      "ontologies[0].counts[0].kind",
    );
    expect(fails(parseSummary({ ontologies: [{ counts: [] }] })).path).toBe(
      "ontologies[0].ontologyId",
    );
  });
});

// ---------------------------------------------------------------- goals

const words = [
  {
    name: "Match",
    role: "match",
    segments: [{ text: "Sector is " }, seg("Fintech", "", "")],
  },
];
const hunt = (over: Record<string, unknown> = {}) => ({
  criteriaJson: '{"rev":1}',
  words,
  rev: 3,
  last: {
    outcome: "FOUNDRY_HUNT_OUTCOME_RAN",
    reached: 40,
    of: 50,
    successCoverage: 0.8,
    at: "2026-11-01T00:00:00Z",
  },
  variants: [
    {
      variant: "v1",
      baseRev: 3,
      why: "FOUNDRY_HUNT_VARIANT_WHY_WIDEN",
      words: [{ text: "Add Developer Tools to sector" }],
      newSubjects: "7",
      samples: [{ type: "Company", id: "c1", name: "Globex" }],
      criteriaJson: '{"rev":2}',
    },
  ],
  nextHuntAt: "2026-11-08T00:00:00Z",
  ...over,
});
const goal = (over: Record<string, unknown> = {}) => ({
  id: "g1",
  ontologyId: "o1",
  text: "Find fintechs we missed",
  createdByUserId: "u1",
  createdAt: "2026-10-01T00:00:00Z",
  updatedAt: "2026-10-02T00:00:00Z",
  ...over,
});

describe("parseGoals", () => {
  it("reads an unmeasured goal, a metric and a hunt", () => {
    const [none, metric, h] = ok(
      parseGoals({
        goals: [
          goal(),
          goal({
            id: "g2",
            metric: {
              queryJson: '{"start":{"type":"Deal"}}',
              pointer: "/count",
              target: {
                value: "1250.5",
                direction: "FOUNDRY_GOAL_DIRECTION_INCREASE",
                by: "2026-12-31",
              },
            },
            watching: "4",
          }),
          goal({ id: "g3", hunt: hunt() }),
        ],
      }),
    );
    expect(none).toMatchObject({
      kind: "unmeasured",
      id: "g1",
      archived: false,
    });
    expect(metric).toMatchObject({
      kind: "metric",
      pointer: "/count",
      target: { value: "1250.5", direction: "increase", by: "2026-12-31" },
      watching: 4,
    });
    expect(h).toMatchObject({
      kind: "hunt",
      criteriaJson: '{"rev":1}',
      rev: 3,
      last: { outcome: "ran", reached: 40, of: 50, successCoverage: 0.8 },
      nextHuntAt: "2026-11-08T00:00:00Z",
    });
    expect(h.kind === "hunt" && h.words).toEqual([
      {
        name: "Match",
        role: "match",
        segments: [
          { text: "Sector is " },
          { value: "Fintech", slot: "n", evidence: "", pointer: "" },
        ],
      },
    ]);
    expect(h.kind === "hunt" && h.variants[0]).toMatchObject({
      variant: "v1",
      why: "widen",
      newSubjects: 7,
      samples: [{ type: "Company", id: "c1", name: "Globex" }],
    });
  });

  it("reads a hunt a partial grantee sees without its criteria, and a metric with no target", () => {
    const [h, m] = ok(
      parseGoals({
        goals: [
          goal({
            hunt: { rev: 1, last: { outcome: "FOUNDRY_HUNT_OUTCOME_NO_AI" } },
          }),
          goal({ metric: { queryJson: "{}", pointer: "/value" } }),
        ],
      }),
    );
    expect(h).toMatchObject({
      kind: "hunt",
      criteriaJson: undefined,
      words: [],
      variants: [],
      last: { outcome: "no_ai", reached: undefined },
    });
    expect(m).toMatchObject({
      kind: "metric",
      pointer: "/value",
      target: undefined,
    });
    expect(ok(parseGoals({}))).toEqual([]);
    for (const [name, outcome] of [
      ["UNCHANGED", "unchanged"],
      ["BUDGET", "budget"],
      ["PAUSED", "paused"],
    ] as const)
      expect(
        ok(
          parseGoals({
            goals: [
              goal({
                hunt: { last: { outcome: `FOUNDRY_HUNT_OUTCOME_${name}` } },
              }),
            ],
          }),
        )[0],
      ).toMatchObject({ last: { outcome } });
    for (const [name, why] of [
      ["NARROW", "narrow"],
      ["PATH", "path"],
      ["SYNONYM", "synonym"],
    ] as const)
      expect(
        ok(
          parseGoals({
            goals: [
              goal({
                hunt: hunt({
                  variants: [
                    {
                      variant: "v",
                      why: `FOUNDRY_HUNT_VARIANT_WHY_${name}`,
                      criteriaJson: "{}",
                    },
                  ],
                }),
              }),
            ],
          }),
        )[0],
      ).toMatchObject({ variants: [{ why }] });
    for (const [name, direction] of [
      ["DECREASE", "decrease"],
      ["HOLD", "hold"],
    ] as const)
      expect(
        ok(
          parseGoals({
            goals: [
              goal({
                metric: {
                  queryJson: "{}",
                  pointer: "/count",
                  target: {
                    value: "1",
                    direction: `FOUNDRY_GOAL_DIRECTION_${name}`,
                  },
                },
              }),
            ],
          }),
        )[0],
      ).toMatchObject({ target: { direction } });
  });

  it.each([
    [
      "a goal that is a metric and a hunt",
      goal({ metric: { queryJson: "{}", pointer: "/count" }, hunt: {} }),
      "invalid",
      "goals[0]",
    ],
    ["a goal with no id", goal({ id: "" }), "missing", "goals[0].id"],
    [
      "a metric query that isn't JSON",
      goal({ metric: { queryJson: "x", pointer: "/count" } }),
      "invalid",
      "goals[0].metric.queryJson",
    ],
    [
      "a metric query that isn't an object",
      goal({ metric: { queryJson: "[]", pointer: "/count" } }),
      "not_an_object",
      "goals[0].metric.queryJson",
    ],
    [
      "a metric with no query",
      goal({ metric: { pointer: "/count" } }),
      "missing",
      "goals[0].metric.queryJson",
    ],
    [
      "a metric pointer that isn't one",
      goal({ metric: { queryJson: "{}", pointer: "/rows" } }),
      "unknown_value",
      "goals[0].metric.pointer",
    ],
    [
      "a target that isn't a decimal",
      goal({
        metric: {
          queryJson: "{}",
          pointer: "/count",
          target: { value: "lots", direction: "FOUNDRY_GOAL_DIRECTION_HOLD" },
        },
      }),
      "invalid",
      "goals[0].metric.target.value",
    ],
    [
      "a target direction that is unknown",
      goal({
        metric: {
          queryJson: "{}",
          pointer: "/count",
          target: { value: "1", direction: "FOUNDRY_GOAL_DIRECTION_SIDEWAYS" },
        },
      }),
      "unknown_value",
      "goals[0].metric.target.direction",
    ],
    [
      "a target day that isn't one",
      goal({
        metric: {
          queryJson: "{}",
          pointer: "/count",
          target: {
            value: "1",
            direction: "FOUNDRY_GOAL_DIRECTION_HOLD",
            by: "soon",
          },
        },
      }),
      "invalid",
      "goals[0].metric.target.by",
    ],
    [
      "criteria that aren't JSON",
      goal({ hunt: { criteriaJson: "{" } }),
      "invalid",
      "goals[0].hunt.criteriaJson",
    ],
    [
      "words without the criteria",
      goal({ hunt: { words } }),
      "invalid",
      "goals[0].hunt.words",
    ],
    [
      "a criterion role that is unknown",
      goal({
        hunt: hunt({ words: [{ name: "x", role: "wish", segments: [] }] }),
      }),
      "unknown_value",
      "goals[0].hunt.words[0].role",
    ],
    [
      "a coverage over one",
      goal({
        hunt: hunt({
          last: { outcome: "FOUNDRY_HUNT_OUTCOME_RAN", successCoverage: 1.5 },
        }),
      }),
      "invalid",
      "goals[0].hunt.last.successCoverage",
    ],
    [
      "an unknown outcome",
      goal({ hunt: hunt({ last: { outcome: "FOUNDRY_HUNT_OUTCOME_LOST" } }) }),
      "unknown_value",
      "goals[0].hunt.last.outcome",
    ],
    [
      "an unknown variant reason",
      goal({
        hunt: hunt({
          variants: [
            {
              variant: "v",
              why: "FOUNDRY_HUNT_VARIANT_WHY_WHIM",
              criteriaJson: "{}",
            },
          ],
        }),
      }),
      "unknown_value",
      "goals[0].hunt.variants[0].why",
    ],
    [
      "a variant with no criteria",
      goal({
        hunt: hunt({
          variants: [{ variant: "v", why: "FOUNDRY_HUNT_VARIANT_WHY_WIDEN" }],
        }),
      }),
      "missing",
      "goals[0].hunt.variants[0].criteriaJson",
    ],
    [
      "a sample with no type",
      goal({
        hunt: hunt({
          variants: [
            {
              variant: "v",
              why: "FOUNDRY_HUNT_VARIANT_WHY_WIDEN",
              criteriaJson: "{}",
              samples: [{ name: "x" }],
            },
          ],
        }),
      }),
      "missing",
      "goals[0].hunt.variants[0].samples[0].type",
    ],
  ])("refuses %s", (_n, g, why, path) => {
    expect(fails(parseGoals({ goals: [g] }))).toMatchObject({ why, path });
  });

  it("reads a goal as Create, Update and Archive answer it", () => {
    expect(
      ok(parseGoalResponse({ goal: goal({ archived: true }) })),
    ).toMatchObject({ archived: true });
    expect(fails(parseGoalResponse({})).path).toBe("goal");
  });
});

const count = (over: Record<string, unknown> = {}) => ({
  name: "Match",
  count: "12",
  unfilled: false,
  samples: [{ type: "Company", id: "c1", name: "Globex" }],
  ...over,
});
describe("parseDraft and parseDryRun", () => {
  it("reads a draft with its words, counts, warnings and cost", () => {
    expect(
      ok(
        parseDraft({
          draft: {
            criteriaJson: "{}",
            words,
            counts: [
              count(),
              count({ name: "Success", unfilled: true, count: 0 }),
              count({ name: "Later", unread: true, count: 0 }),
            ],
            warnings: ["Reads a current value"],
            usdMicros: "2500",
          },
        }),
      ),
    ).toMatchObject({
      kind: "draft",
      criteriaJson: "{}",
      counts: [
        { name: "Match", count: 12, unfilled: false },
        { name: "Success", unfilled: true, unread: false, count: 0 },
        { name: "Later", unfilled: false, unread: true, count: 0 },
      ],
      warnings: ["Reads a current value"],
      usdMicros: 2500,
    });
  });
  it("reads why a draft couldn't be made", () => {
    for (const [name, why] of [
      ["NO_SUBJECT_TYPE", "no_subject_type"],
      ["NO_DECISION_DATA", "no_decision_data"],
      ["NO_SUCCESS_DATA", "no_success_data"],
    ] as const)
      expect(ok(parseDraft({ cannot: `FOUNDRY_HUNT_CANNOT_${name}` }))).toEqual(
        { kind: "cannot", why },
      );
  });
  it("refuses neither, both, an unknown reason and a draft with no criteria", () => {
    expect(fails(parseDraft({})).why).toBe("invalid");
    expect(
      fails(
        parseDraft({
          draft: {},
          cannot: "FOUNDRY_HUNT_CANNOT_NO_SUBJECT_TYPE",
        }),
      ).why,
    ).toBe("invalid");
    expect(
      fails(parseDraft({ cannot: "FOUNDRY_HUNT_CANNOT_UNSPECIFIED" })).why,
    ).toBe("unknown_value");
    expect(fails(parseDraft({ draft: {} })).path).toBe("draft.criteriaJson");
  });
  it("reads a dry run", () => {
    expect(
      ok(parseDryRun({ words, counts: [count()], warnings: ["w"] })),
    ).toMatchObject({
      words: [{ role: "match" }],
      counts: [{ count: 12 }],
      warnings: ["w"],
    });
    expect(ok(parseDryRun({}))).toEqual({
      words: [],
      counts: [],
      warnings: [],
    });
    expect(fails(parseDryRun({ counts: [count({ count: "-1" })] })).path).toBe(
      "counts[0].count",
    );
    expect(fails(parseDryRun({ warnings: [1] })).path).toBe("warnings[0]");
  });
});

describe("parseSettings", () => {
  it("reads the switches, the cap and what the agent can do", () => {
    expect(
      ok(
        parseSettings({
          settings: {
            enabled: true,
            agentEnabled: true,
            monthlyUsdMicros: "5000000",
            mutedFamilies: [
              "FOUNDRY_FINDING_FAMILY_VOLUME",
              "FOUNDRY_FINDING_FAMILY_HUNT",
            ],
            effectiveMonthlyUsdMicros: "5000000",
            spentUsdMicros: "1200000",
            agentAvailable: false,
            agentUnavailableReason: "Ollama takes two calls at once",
          },
        }),
      ),
    ).toEqual({
      enabled: true,
      agentEnabled: true,
      monthlyUsdMicros: 5_000_000,
      mutedFamilies: ["volume", "hunt"],
      effectiveMonthlyUsdMicros: 5_000_000,
      spentUsdMicros: 1_200_000,
      agentAvailable: false,
      agentUnavailableReason: "Ollama takes two calls at once",
    });
    expect(ok(parseSettings({ settings: {} }))).toMatchObject({
      enabled: false,
      monthlyUsdMicros: undefined,
      mutedFamilies: [],
    });
  });
  it("refuses a missing body, an unknown family and a cap that isn't a count", () => {
    expect(fails(parseSettings({})).path).toBe("settings");
    expect(
      fails(parseSettings({ settings: { mutedFamilies: ["x"] } })).path,
    ).toBe("settings.mutedFamilies[0]");
    expect(
      fails(parseSettings({ settings: { monthlyUsdMicros: "-1" } })).why,
    ).toBe("wrong_type");
    expect(fails(parseSettings({ settings: { enabled: "on" } })).why).toBe(
      "wrong_type",
    );
  });
});

// ---------------------------------------------------------------- names and paths

describe("names and paths", () => {
  it("writes enum parameters as the REST names them", () => {
    expect(kindParam("lead")).toBe("FOUNDRY_FINDING_KIND_LEAD");
    expect(tabParam("health")).toBe("FOUNDRY_FINDING_TAB_HEALTH");
    expect(familyParam("segment_trend")).toBe(
      "FOUNDRY_FINDING_FAMILY_SEGMENT_TREND",
    );
    expect(dismissParam("not_a_fit")).toBe("FOUNDRY_DISMISS_REASON_NOT_A_FIT");
  });
  it("reads a link's tab, the Decisions tab for anything else", () => {
    expect(tabOf("leads")).toBe("leads");
    expect(tabOf("health")).toBe("health");
    expect(tabOf("<script>")).toBe("decisions");
    expect(tabOf(null)).toBe("decisions");
  });
  it("builds the area's links, carrying the view", () => {
    expect(decisionsPaths.decisions()).toBe("/decisions");
    expect(decisionsPaths.ontologyDecisions("o 1")).toBe("/decisions/o%201");
    expect(decisionsPaths.ontologyDecisions("o", { dismissed: true })).toBe(
      "/decisions/o?dismissed=1",
    );
    expect(
      decisionsPaths.finding("o", "fp", {
        tab: "health",
        goalId: "g",
        dismissed: true,
      }),
    ).toBe("/decisions/o/fp?tab=health&goal=g&dismissed=1");
    expect(decisionsPaths.ontologyDecisions("o", { tab: "decisions" })).toBe(
      "/decisions/o",
    );
    expect(
      decisionsPaths.ontologyDecisions("o", { tab: "leads", goalId: "g1" }),
    ).toBe("/decisions/o?tab=leads&goal=g1");
    expect(decisionsPaths.finding("o", "ab/cd")).toBe("/decisions/o/ab%2Fcd");
  });
  it("writes a list's filters as the REST reads them", () => {
    expect(listQuery({})).toBe("pageSize=50");
    expect(
      listQuery(
        {
          tab: "leads",
          kind: "lead",
          status: ["acknowledged", "accepted"],
          goalId: "g1",
          subject: { type: "Company", id: "co 1" },
        },
        "tok",
      ),
    ).toBe(
      "status=FOUNDRY_FINDING_STATUS_ACKNOWLEDGED&status=FOUNDRY_FINDING_STATUS_ACCEPTED&kind=FOUNDRY_FINDING_KIND_LEAD&tab=FOUNDRY_FINDING_TAB_LEADS&goalId=g1&subject=Company%3Aco+1&pageSize=50&pageToken=tok",
    );
  });
});

// ---------------------------------------------------------------- calls

const insight = () => finding(base());
const theLead = () => finding(lead());
const root = "/v1/workspaces/w1/foundry/ontologies/o1";

describe("the findings calls", () => {
  it("lists every page, stopping at a repeated token, and keeps the last page's run", async () => {
    call
      .mockResolvedValueOnce({
        findings: [base()],
        nextPageToken: "t1",
        enabled: true,
      })
      .mockResolvedValueOnce({
        findings: [],
        nextPageToken: "t2",
        enabled: true,
      })
      .mockResolvedValueOnce({
        findings: [lead()],
        nextPageToken: "t2",
        latestRun: run(),
        enabled: true,
      });
    const page = await findingQueries
      .list("w1", "o1", { status: ["new"] })
      .queryFn();
    expect(page.findings.map((f) => f.kind)).toEqual(["insight", "lead"]);
    expect(page.latestRun?.status).toBe("published");
    expect(call.mock.calls.map((c) => c[0])).toEqual([
      `${root}/findings?status=FOUNDRY_FINDING_STATUS_NEW&pageSize=50`,
      `${root}/findings?status=FOUNDRY_FINDING_STATUS_NEW&pageSize=50&pageToken=t1`,
      `${root}/findings?status=FOUNDRY_FINDING_STATUS_NEW&pageSize=50&pageToken=t2`,
    ]);
  });

  it("stops when a page has no next token, and keys by workspace, ontology and filter", async () => {
    call.mockResolvedValueOnce({ findings: [base()], enabled: true });
    const q = findingQueries.list("w1", "o1", { tab: "leads", kind: "lead" });
    expect(q.queryKey.slice(0, 4)).toEqual([
      "w1",
      "ontology",
      "o1",
      "findings",
    ]);
    expect((await q.queryFn()).findings).toHaveLength(1);
    expect(call).toHaveBeenCalledTimes(1);
    // One lead by its subject is its own key, and a goal's list sits under goals.
    const key = (subject?: { type: string; id: string }) =>
      findingQueries.list("w1", "o1", { subject }).queryKey.join("/");
    expect(key({ type: "Company", id: "co1" })).not.toBe(key());
    expect(goalsKey("w1", "o1")).toEqual(["w1", "ontology", "o1", "goals"]);
  });

  it("throws a typed failure for an answer it can't read", async () => {
    call.mockResolvedValueOnce({
      findings: [{ kind: "FOUNDRY_FINDING_KIND_X" }],
    });
    await expect(
      findingQueries.list("w1", "o1").queryFn(),
    ).rejects.toBeInstanceOf(FindingsParseError);
    call.mockResolvedValueOnce({ finding: { fingerprint: "" } });
    const e = await findingQueries
      .get("w1", "o1", FP)
      .queryFn()
      .catch((x: unknown) => x);
    expect(e).toBeInstanceOf(FindingsParseError);
    expect((e as FindingsParseError).failure.path).toBe("finding.kind");
  });

  it("gets a finding, the summary (polled faster while a run is live) and the settings", async () => {
    call.mockResolvedValueOnce({ finding: base() });
    expect((await findingQueries.get("w1", "o1", FP).queryFn()).kind).toBe(
      "insight",
    );
    expect(call.mock.calls[0]![0]).toBe(`${root}/findings/${FP}`);
    call.mockResolvedValueOnce({
      ontologies: [{ ontologyId: "o1", running: true }],
    });
    const summary = findingQueries.summary("w1");
    expect(await summary.queryFn()).toHaveLength(1);
    expect(
      summary.refetchInterval({
        state: { data: [{ ontologyId: "o", counts: [], running: true }] },
      }),
    ).toBe(15_000);
    expect(summary.refetchInterval({ state: { data: [] } })).toBe(60_000);
    expect(summary.refetchInterval({ state: {} })).toBe(60_000);
    call.mockResolvedValueOnce({ settings: { enabled: true } });
    expect((await findingQueries.settings("w1").queryFn()).enabled).toBe(true);
    expect(call.mock.calls[2]![0]).toBe(
      "/v1/workspaces/w1/foundry/findings-settings",
    );
  });

  it("re-checks, and reports whether every claim held", async () => {
    call.mockResolvedValueOnce({
      finding: base(),
      holds: false,
      changes: [{ text: "moved" }],
    });
    const r = await checkFinding("w1", "o1", insight());
    expect(r.holds).toBe(false);
    expect(call).toHaveBeenCalledWith(`${root}/findings/${FP}:check`, {});
    expect(track).toHaveBeenCalledWith("finding_rechecked", {
      kind: "insight",
      family: "breaks",
      status: "new",
      holds: false,
    });
  });

  it("acknowledges, accepts, dismisses and restores, reporting each once it is saved", async () => {
    call.mockResolvedValue({ finding: base() });
    await acknowledgeFinding("w1", "o1", insight());
    await acceptFinding("w1", "o1", insight(), "o1");
    await dismissFinding("w1", "o1", insight());
    await restoreFinding("w1", "o1", insight());
    expect(call.mock.calls).toEqual([
      [`${root}/findings/${FP}:acknowledge`, {}],
      [`${root}/findings/${FP}:accept`, { optionId: "o1" }],
      [`${root}/findings/${FP}:dismiss`, {}],
      [`${root}/findings/${FP}:restore`, {}],
    ]);
    expect(track.mock.calls.map((c) => c[0])).toEqual([
      "finding_acknowledged",
      "finding_accepted",
      "finding_dismissed",
      "finding_restored",
    ]);
  });

  it("dismisses a lead only with a reason, and reports the reason", async () => {
    await expect(dismissFinding("w1", "o1", theLead())).rejects.toThrow(
      /reason/,
    );
    expect(call).not.toHaveBeenCalled();
    call.mockResolvedValueOnce({
      finding: lead(
        {},
        {
          status: "FOUNDRY_FINDING_STATUS_DISMISSED",
          dismissReason: "FOUNDRY_DISMISS_REASON_NOT_A_FIT",
        },
      ),
    });
    await dismissFinding("w1", "o1", theLead(), "not_a_fit");
    expect(call).toHaveBeenCalledWith(`${root}/findings/${FP}:dismiss`, {
      reason: "FOUNDRY_DISMISS_REASON_NOT_A_FIT",
    });
    expect(track.mock.calls.map((c) => c[0])).toEqual([
      "finding_dismissed",
      "lead_dismissed",
    ]);
    expect(track).toHaveBeenLastCalledWith("lead_dismissed", {
      reason: "not_a_fit",
    });
  });

  it("reports nothing when a call is refused or its answer isn't read", async () => {
    call.mockRejectedValueOnce(new Error("refused"));
    await expect(acknowledgeFinding("w1", "o1", insight())).rejects.toThrow(
      "refused",
    );
    call.mockResolvedValueOnce({});
    await expect(
      restoreFinding("w1", "o1", insight()),
    ).resolves.toBeUndefined();
    call.mockResolvedValueOnce({ finding: { kind: 4 } });
    await expect(
      acceptFinding("w1", "o1", insight(), "o1"),
    ).rejects.toBeInstanceOf(FindingsParseError);
    expect(track.mock.calls.map((c) => c[0])).toEqual(["finding_restored"]);
  });

  it("asks a run, or hunts a goal now, which it reports", async () => {
    call.mockResolvedValue({ dueAt: "2026-11-02T00:00:00Z" });
    expect(await discoverFindings("w1", "o1")).toBe("2026-11-02T00:00:00Z");
    expect(call).toHaveBeenLastCalledWith(`${root}/findings:discover`, {});
    expect(track).not.toHaveBeenCalled();
    await discoverFindings("w1", "o1", "g1");
    expect(call).toHaveBeenLastCalledWith(`${root}/findings:discover`, {
      goalId: "g1",
    });
    expect(track).toHaveBeenCalledWith("hunt_requested");
  });
});

describe("the goals calls", () => {
  it("lists active goals, or archived ones", async () => {
    call.mockResolvedValue({ goals: [goal()] });
    expect(await goalQueries.list("w1", "o1").queryFn()).toHaveLength(1);
    expect(call).toHaveBeenLastCalledWith(`${root}/goals`);
    await goalQueries.list("w1", "o1", true).queryFn();
    expect(call).toHaveBeenLastCalledWith(`${root}/goals?archived=true`);
    expect(goalQueries.list("w1", "o1", true).queryKey).toEqual([
      "w1",
      "ontology",
      "o1",
      "goals",
      "archived",
    ]);
  });

  it("creates a goal, reporting what it measures", async () => {
    call.mockResolvedValue({ goal: goal() });
    await createGoal("w1", "o1", { text: "t" });
    await createGoal("w1", "o1", {
      text: "t",
      metric: { queryJson: "{}", pointer: "/count" },
    });
    await createGoal("w1", "o1", { text: "t", hunt: { criteriaJson: "{}" } });
    expect(track.mock.calls).toEqual([
      ["goal_created", { kind: "unmeasured" }],
      ["goal_created", { kind: "metric" }],
      ["goal_created", { kind: "hunt" }],
    ]);
    expect(call).toHaveBeenCalledWith(`${root}/goals`, { text: "t" });
  });

  it("updates, archives, confirms and dismisses", async () => {
    call.mockResolvedValue({ goal: goal() });
    await updateGoal("w1", "o1", "g 1", { text: "x", expectedRev: 2 });
    await archiveGoal("w1", "o1", "g1");
    await confirmVariant("w1", "o1", "g1", "v1", 3);
    await dismissVariant("w1", "o1", "g1", "v1");
    expect(call.mock.calls).toEqual([
      [`${root}/goals/g%201`, { text: "x", expectedRev: 2 }, "PATCH"],
      [`${root}/goals/g1:archive`, {}],
      [`${root}/goals/g1/variants/v1:confirm`, { rev: 3 }],
      [`${root}/goals/g1/variants/v1:dismiss`, {}],
    ]);
  });

  it("drafts a hunt and reports the outcome, and dry-runs criteria", async () => {
    call.mockResolvedValueOnce({
      draft: { criteriaJson: "{}", words, counts: [count()] },
    });
    expect((await draftHunt("w1", "o1", "find them")).kind).toBe("draft");
    call.mockResolvedValueOnce({
      cannot: "FOUNDRY_HUNT_CANNOT_NO_SUCCESS_DATA",
    });
    expect(await draftHunt("w1", "o1", "find them")).toEqual({
      kind: "cannot",
      why: "no_success_data",
    });
    expect(track.mock.calls).toEqual([
      ["hunt_drafted", { outcome: "draft" }],
      ["hunt_drafted", { outcome: "no_success_data" }],
    ]);
    expect(call).toHaveBeenCalledWith(`${root}/goals:draft-hunt`, {
      text: "find them",
    });
    call.mockResolvedValueOnce({ counts: [count()], words });
    expect((await dryRunHunt("w1", "o1", "{}")).counts[0]!.count).toBe(12);
    expect(call).toHaveBeenLastCalledWith(`${root}/goals:dry-run`, {
      criteriaJson: "{}",
    });
  });
});

describe("updateSettings", () => {
  it("sends only what changed, with int64 as text, and reports each switch", async () => {
    call.mockResolvedValue({ settings: { enabled: true } });
    await updateSettings("w1", {
      enabled: true,
      agentEnabled: false,
      monthlyUsdMicros: 0,
    });
    expect(call).toHaveBeenLastCalledWith(
      "/v1/workspaces/w1/foundry/findings-settings",
      { enabled: true, agentEnabled: false, monthlyUsdMicros: "0" },
      "PATCH",
    );
    expect(track.mock.calls.map((c) => c[1])).toEqual([
      { field: "enabled" },
      { field: "agent" },
      { field: "cap" },
    ]);
  });
  it("clears the muted families with an empty list", async () => {
    call.mockResolvedValue({ settings: {} });
    await updateSettings("w1", { mutedFamilies: [] });
    expect(call).toHaveBeenLastCalledWith(
      "/v1/workspaces/w1/foundry/findings-settings",
      { mutedFamilies: [], setMutedFamilies: true },
      "PATCH",
    );
    await updateSettings("w1", { mutedFamilies: ["volume"] });
    expect(call.mock.calls.at(-1)![1]).toEqual({
      mutedFamilies: ["FOUNDRY_FINDING_FAMILY_VOLUME"],
      setMutedFamilies: true,
    });
    expect(track).toHaveBeenLastCalledWith("findings_settings_changed", {
      field: "muted_families",
    });
  });
});

// ---------------------------------------------------------------- what pages show

describe("evalOperand", () => {
  const proof = ok(
    parseProof(
      proofJson({
        evidence: [
          evidence("e1", {
            resolved: {
              "/n": { k: "num", v: "412" },
              "/m": { k: "num", v: "100" },
              "/z": { k: "num", v: "0" },
              "/p": { k: "period", start: 1, end: 2 },
              "/l": { k: "label", v: "x" },
            },
          }),
          evidence("e2"),
        ],
      }),
      false,
    ),
  );
  const ref = (p: string) => ({ k: "ref" as const, e: "e1", p });
  const num = (v: string) => ({
    k: "const" as const,
    name: "c",
    v: { k: "num" as const, v },
  });
  it("computes the arithmetic from the recorded answers", () => {
    expect(evalOperand(ref("/n"), proof)).toBe(412);
    expect(evalOperand({ k: "diff", a: ref("/n"), b: ref("/m") }, proof)).toBe(
      312,
    );
    expect(
      evalOperand({ k: "ratio", a: ref("/n"), b: ref("/m") }, proof),
    ).toBeCloseTo(4.12);
    expect(evalOperand({ k: "mul", a: ref("/m"), b: num("3") }, proof)).toBe(
      300,
    );
    expect(evalOperand({ k: "max", a: ref("/m"), b: ref("/n") }, proof)).toBe(
      412,
    );
    expect(
      evalOperand(
        { k: "abs", a: { k: "diff", a: ref("/m"), b: ref("/n") } },
        proof,
      ),
    ).toBe(312);
    expect(evalOperand({ k: "sqrt", a: num("9") }, proof)).toBe(3);
    expect(evalOperand({ k: "sum", of: [ref("/n"), ref("/m")] }, proof)).toBe(
      512,
    );
  });
  it("computes nothing it can't: a date, a label, a missing value, a division by zero, a negative root, a series", () => {
    expect(evalOperand(ref("/p"), proof)).toBeUndefined();
    expect(evalOperand(ref("/l"), proof)).toBeUndefined();
    expect(evalOperand(ref("/missing"), proof)).toBeUndefined();
    expect(
      evalOperand({ k: "ratio", a: ref("/n"), b: ref("/z") }, proof),
    ).toBeUndefined();
    expect(evalOperand({ k: "sqrt", a: num("-4") }, proof)).toBeUndefined();
    expect(
      evalOperand({ k: "sum", of: [ref("/n"), ref("/missing")] }, proof),
    ).toBeUndefined();
    expect(
      evalOperand({ k: "abs", a: ref("/missing") }, proof),
    ).toBeUndefined();
    expect(
      evalOperand({ k: "sqrt", a: ref("/missing") }, proof),
    ).toBeUndefined();
    expect(
      evalOperand({ k: "const", name: "c", v: null }, proof),
    ).toBeUndefined();
    expect(
      evalOperand({ k: "const", name: "c", v: { k: "label", v: "x" } }, proof),
    ).toBeUndefined();
    expect(
      evalOperand({ k: "series", of: "points", refs: ["e1"] }, proof),
    ).toBeUndefined();
    expect(
      evalOperand({ k: "days", a: ref("/n"), b: ref("/m") }, proof),
    ).toBeUndefined();
    for (const k of ["diff", "mul", "max"] as const) {
      expect(
        evalOperand({ k, a: ref("/missing"), b: ref("/n") }, proof),
        k,
      ).toBeUndefined();
      expect(
        evalOperand({ k, a: ref("/n"), b: ref("/missing") }, proof),
        k,
      ).toBeUndefined();
    }
  });
  it("words a comparison with its numbers when they compute", () => {
    expect(
      compareText(
        {
          id: "x",
          refs: [],
          kind: "compare",
          l: ref("/n"),
          op: ">",
          r: num("0"),
        },
        proof,
      ),
    ).toBe("412 > 0");
    expect(
      compareText(
        {
          id: "x",
          refs: [],
          kind: "compare",
          l: ref("/p"),
          op: "<",
          r: num("1"),
        },
        proof,
      ),
    ).toBeUndefined();
    expect(numberText(1234.5678)).toBe("1,234.57");
  });
  it("finds the evidence a claim reads, once, in the proof's order", () => {
    expect(claimEvidence(proof, ["c1", "c2"]).map((e) => e.id)).toEqual(["e1"]);
    expect(claimEvidence(proof, []).map((e) => e.id)).toEqual([]);
  });
});

describe("parseImpact", () => {
  it("reads what a removal opens, resolves, gains and loses", () => {
    expect(
      parseImpact({
        kind: "impact",
        opened: ["c1"],
        resolved: ["c2"],
        gained: [{ pred: "derived:a", args: [] }],
        lost: [{ pred: "derived:b" }],
      }),
    ).toEqual({
      opened: ["c1"],
      resolved: ["c2"],
      gained: ["derived:a"],
      lost: ["derived:b"],
    });
    expect(parseImpact({ kind: "impact" })).toEqual({
      opened: [],
      resolved: [],
      gained: [],
      lost: [],
    });
  });
  it("refuses another answer and malformed lists", () => {
    expect(parseImpact({ kind: "query" })).toBeUndefined();
    expect(parseImpact(null)).toBeUndefined();
    expect(parseImpact({ kind: "impact", opened: [1] })).toBeUndefined();
    expect(parseImpact({ kind: "impact", opened: [""] })).toBeUndefined();
    expect(parseImpact({ kind: "impact", lost: ["x"] })).toBeUndefined();
    expect(parseImpact({ kind: "impact", gained: "x" })).toBeUndefined();
  });
});

describe("fromReadAnswer and fromHistory", () => {
  it("adapts a typed query's answer to what the Analyst draws", () => {
    const v = fromReadAnswer({
      read: { query: { start: { type: "Invoice" }, return: { count: {} } } },
      answer: { kind: "query", result: { kind: "count", count: 3 } },
    });
    expect(v?.output).toEqual({ kind: "count", count: 3 });
    expect(v?.query.start.type).toBe("Invoice");
  });
  it("refuses a read that isn't a query, a malformed query, or another answer", () => {
    const q = { start: { type: "Invoice" }, return: { count: {} } };
    expect(
      fromReadAnswer({ read: { entity: {} }, answer: { kind: "query" } }),
    ).toBeUndefined();
    expect(
      fromReadAnswer({
        read: { query: { nope: 1 } },
        answer: { kind: "query", result: { kind: "count", count: 1 } },
      }),
    ).toBeUndefined();
    expect(
      fromReadAnswer({ read: { query: q }, answer: { kind: "entity" } }),
    ).toBeUndefined();
    expect(
      fromReadAnswer({ read: { query: q }, answer: undefined }),
    ).toBeUndefined();
    expect(
      fromReadAnswer({
        read: { query: q },
        answer: { kind: "query", result: { kind: "nope" } },
      }),
    ).toBeUndefined();
  });
  it("draws a stored series as a line, one point a day", () => {
    const v = fromHistory({
      answer: {
        kind: "history",
        series: "s1",
        points: [
          { day: "2026-09-01", n: 40, mean: 12 },
          { day: "2026-10-01", n: 41, mean: 14.5 },
        ],
      },
    });
    expect(v?.kind).toBe("line");
    expect(v?.output).toMatchObject({
      kind: "grouped_aggregate",
      total_groups: 2,
      groups: [
        { value: "2026-09-01", aggregate: 12, values: 40 },
        { value: "2026-10-01", aggregate: 14.5, values: 41 },
      ],
    });
  });
  it("refuses a history that isn't one", () => {
    expect(fromHistory({ answer: { kind: "query" } })).toBeUndefined();
    expect(
      fromHistory({ answer: { kind: "history", points: [] } }),
    ).toBeUndefined();
    expect(
      fromHistory({ answer: { kind: "history", points: "x" } }),
    ).toBeUndefined();
    expect(
      fromHistory({
        answer: { kind: "history", points: [{ day: "soon", n: 1, mean: 1 }] },
      }),
    ).toBeUndefined();
    expect(
      fromHistory({
        answer: {
          kind: "history",
          points: [{ day: "2026-09-01", n: "1", mean: 1 }],
        },
      }),
    ).toBeUndefined();
    expect(
      fromHistory({
        answer: {
          kind: "history",
          points: [{ day: "2026-09-01", n: 1, mean: NaN }],
        },
      }),
    ).toBeUndefined();
    expect(fromHistory({ answer: undefined })).toBeUndefined();
  });
  it("says where each read was asked", () => {
    expect(
      readAtText({
        k: "live",
        loadId: "l",
        versionId: "v",
        askedOn: "2026-11-01",
      }),
    ).toBe("Read on 2026-11-01");
    expect(
      readAtText({
        k: "recorded",
        loadId: "l",
        versionId: "v",
        askedOn: "2026-10-01",
      }),
    ).toBe("As recorded 2026-10-01");
    expect(
      readAtText({
        k: "history",
        series: "s",
        from: "2026-09-01",
        to: "2026-10-01",
      }),
    ).toBe("History from 2026-09-01 to 2026-10-01");
  });
});

describe("words, groups and labels", () => {
  const f = (over: Record<string, unknown> = {}): Finding =>
    finding(base(over));
  it("writes words as plain text, each value as it displays", () => {
    expect(
      segmentsText([
        { text: "a " },
        { value: "1", slot: "n", evidence: "e", pointer: "/p" },
      ]),
    ).toBe("a 1");
    expect(findingTitle(f())).toBe("There are 412 rule breaks.");
  });
  it("groups findings as the sidebar lists them, keeping their order", () => {
    const status = (s: string, fp: string, extra = {}) =>
      f({ fingerprint: fp, status: `FOUNDRY_FINDING_STATUS_${s}`, ...extra });
    const groups = groupFindings([
      status("NEW", "a"),
      status("ACKNOWLEDGED", "b"),
      status("ACCEPTED", "c", { accepted: { optionId: "o" } }),
      status("STALE", "d", {
        stale: {
          reason: "FOUNDRY_FINDING_STALE_REASON_ACTED",
          was: "FOUNDRY_FINDING_STATUS_NEW",
        },
      }),
      status("DISMISSED", "e"),
      status("NEW", "g"),
    ]);
    expect(
      Object.fromEntries(
        Object.entries(groups).map(([k, v]) => [
          k,
          v.map((x) => x.base.fingerprint),
        ]),
      ),
    ).toEqual({
      new: ["a", "g"],
      kept: ["b", "c"],
      stale: ["d"],
      dismissed: ["e"],
    });
  });
  it("names where a finding stands: a lead is Following up, one acted on says so", () => {
    expect(statusLabel(f())).toBe("New");
    expect(
      statusLabel(f({ status: "FOUNDRY_FINDING_STATUS_ACKNOWLEDGED" })),
    ).toBe("Acknowledged");
    expect(
      statusLabel(
        finding(lead({}, { status: "FOUNDRY_FINDING_STATUS_ACKNOWLEDGED" })),
      ),
    ).toBe("Following up");
    expect(statusLabel(f({ status: "FOUNDRY_FINDING_STATUS_DISMISSED" }))).toBe(
      "Dismissed",
    );
    const stale = (reason: string) =>
      f({
        status: "FOUNDRY_FINDING_STATUS_STALE",
        stale: {
          reason: `FOUNDRY_FINDING_STALE_REASON_${reason}`,
          was: "FOUNDRY_FINDING_STATUS_NEW",
        },
      });
    expect(statusLabel(stale("ACTED"))).toBe("Acted on");
    expect(statusLabel(stale("NOT_REFOUND"))).toBe("No longer holds");
    expect(
      statusLabel(
        f({
          status: "FOUNDRY_FINDING_STATUS_ACCEPTED",
          accepted: { optionId: "o" },
        }),
      ),
    ).toBe("Accepted");
  });
  it("tags what the model wrote and how the refuter treated it", () => {
    expect(findingTags(f())).toEqual([]);
    expect(
      findingTags(
        f({
          origin: "FOUNDRY_FINDING_ORIGIN_AGENT",
          challenge: "FOUNDRY_FINDING_CHALLENGE_SURVIVED",
        }),
      ).map((t) => t.label),
    ).toEqual(["Written by the model", "Survived a challenge"]);
    expect(
      findingTags(
        f({ challenge: "FOUNDRY_FINDING_CHALLENGE_UNCHALLENGED" }),
      ).map((t) => t.label),
    ).toEqual(["Not challenged"]);
    expect(
      findingTags(f({ challenge: "FOUNDRY_FINDING_CHALLENGE_CHALLENGED" })).map(
        (t) => t.label,
      ),
    ).toEqual(["Challenged"]);
  });
  it("counts a tab's open findings from the summary", () => {
    const summary = {
      ontologyId: "o",
      running: false,
      counts: [
        { kind: "insight" as const, tab: "health" as const, open: 5, new: 2 },
        { kind: "lead" as const, tab: "leads" as const, open: 3, new: 1 },
        { kind: "emerging" as const, tab: "health" as const, open: 1, new: 0 },
      ],
    };
    expect(tabCounts(summary, "health")).toEqual({ open: 6, new: 2 });
    expect(tabCounts(summary, "decisions")).toEqual({ open: 0, new: 0 });
    expect(tabCounts(undefined, "leads")).toEqual({ open: 0, new: 0 });
  });
});

describe("decisionsLocation", () => {
  it("reads the ontology, finding and view an address names", () => {
    expect(
      decisionsLocation(
        "/decisions/o%201/ab",
        "?tab=leads&goal=g1&dismissed=1",
      ),
    ).toEqual({
      ontologyId: "o 1",
      fingerprint: "ab",
      tab: "leads",
      goalId: "g1",
      dismissed: true,
    });
    expect(decisionsLocation("/decisions/o", "")).toEqual({
      ontologyId: "o",
      fingerprint: undefined,
      tab: "decisions",
      goalId: undefined,
      dismissed: false,
    });
    expect(decisionsLocation("/decisions", "")).toBeUndefined();
    expect(decisionsLocation("/ask/o", "")).toBeUndefined();
  });
});

describe("what an empty list says", () => {
  const runOf = (over: Record<string, unknown> = {}): Run =>
    ok(parseFindingsPage({ latestRun: run(over) })).latestRun!;
  const state = (status: string, extra: Record<string, unknown> = {}) =>
    runOf({
      status: `FOUNDRY_FINDING_RUN_STATUS_${status}`,
      skipped: [],
      ...extra,
    });
  it("says the switch is off, or there is no load, before anything else", () => {
    expect(emptiness({ enabled: false, hasLoad: true, shown: 3 })).toEqual({
      kind: "off",
    });
    expect(emptiness({ enabled: true, hasLoad: false, shown: 3 })).toEqual({
      kind: "no_load",
    });
  });
  it("says nothing of a list that has findings", () => {
    expect(
      emptiness({
        enabled: true,
        hasLoad: true,
        shown: 1,
        run: state("FAILED"),
      }),
    ).toBeUndefined();
  });
  it("names the run's state behind an empty list", () => {
    const e = (run?: Run) =>
      emptiness({ enabled: true, hasLoad: true, shown: 0, run })?.kind;
    expect(e(undefined)).toBe("before_first_run");
    expect(e(state("RUNNING"))).toBe("pending");
    expect(e(state("PAUSED"))).toBe("paused");
    expect(e(state("DEFERRED"))).toBe("busy");
    expect(e(state("FAILED"))).toBe("failed");
    expect(e(state("STALE"))).toBe("failed");
    expect(e(state("INCOMPLETE"))).toBe("incomplete");
    expect(e(state("PUBLISHED", { skipped: ["too_broad"] }))).toBe(
      "all_skipped",
    );
    expect(e(state("PUBLISHED"))).toBe("nothing");
  });
  it("notes a run that didn't finish, a spent budget and a model left out", () => {
    const ids = (r: Run | undefined, available?: boolean) =>
      runNote(r, available).map((n) => n.id);
    expect(ids(undefined)).toEqual([]);
    expect(
      ids(state("PUBLISHED", { agent: "FOUNDRY_FINDING_AGENT_STATE_RAN" })),
    ).toEqual([]);
    expect(
      ids(state("RUNNING", { agent: "FOUNDRY_FINDING_AGENT_STATE_RAN" })),
    ).toEqual(["pending"]);
    expect(
      ids(state("FAILED", { agent: "FOUNDRY_FINDING_AGENT_STATE_RAN" })),
    ).toEqual(["failed"]);
    expect(
      ids(state("STALE", { agent: "FOUNDRY_FINDING_AGENT_STATE_RAN" })),
    ).toEqual(["failed"]);
    expect(
      ids(state("INCOMPLETE", { agent: "FOUNDRY_FINDING_AGENT_STATE_RAN" })),
    ).toEqual(["incomplete"]);
    expect(
      ids(state("PAUSED", { agent: "FOUNDRY_FINDING_AGENT_STATE_RAN" })),
    ).toEqual(["paused"]);
    expect(
      ids(state("DEFERRED", { agent: "FOUNDRY_FINDING_AGENT_STATE_RAN" })),
    ).toEqual(["busy"]);
    expect(
      ids(
        state("PUBLISHED", {
          skipped: ["budget"],
          agent: "FOUNDRY_FINDING_AGENT_STATE_RAN",
        }),
      ),
    ).toEqual(["budget"]);
    expect(
      runNote(state("PUBLISHED", { agentReason: "No AI provider" }), true)[0]!
        .text,
    ).toBe("The model’s part is paused: No AI provider");
    expect(
      runNote(state("PUBLISHED", { agentReason: "" }), undefined)[0]!.text,
    ).toBe("The model’s part is paused.");
    expect(runNote(state("PUBLISHED"), false)[0]!.text).toBe(
      "Decisions need an AI provider that takes several calls at once; insights still appear.",
    );
  });
});

describe("hunts", () => {
  it("words the last pass and its success coverage", () => {
    expect(huntLastText(undefined)).toBe("It hasn’t hunted yet");
    expect(huntLastText({ outcome: "ran", reached: 40, of: 50 })).toBe(
      "The last pass ran · reached 40 of 50",
    );
    expect(huntLastText({ outcome: "no_ai" })).toContain("without the model");
    expect(huntLastText({ outcome: "unchanged" })).toContain(
      "didn’t run again",
    );
    expect(huntLastText({ outcome: "budget" })).toContain("budget");
    expect(huntLastText({ outcome: "paused" })).toContain("paused");
    expect(coverageText({ outcome: "ran", successCoverage: 0.8 })).toContain(
      "80%",
    );
    expect(coverageText({ outcome: "ran" })).toBeUndefined();
    expect(coverageText(undefined)).toBeUndefined();
  });
});

describe("withTile", () => {
  const query = { start: { type: "Invoice" }, return: { count: {} } };
  const empty = { v: 1 as const, tiles: [], layout: { rows: [] } };
  it("adds a tile in a row of its own, last, reading the current load", () => {
    const next = withTile(empty, {
      ontologyId: "o1",
      evidenceId: "e1",
      title: " Rule breaks ",
      query,
    })!;
    expect(next.layout.rows).toEqual([["f-e1"]]);
    expect(next.tiles[0]).toEqual({
      id: "f-e1",
      title: "Rule breaks",
      ontology_id: "o1",
      load: { kind: "current" },
      query,
      visual: {},
    });
    const again = withTile(next, {
      ontologyId: "o1",
      evidenceId: "E1",
      title: "Again",
      query,
    })!;
    expect(again.tiles.map((t) => t.id)).toEqual(["f-e1", "f-e1-2"]);
    expect(again.layout.rows).toEqual([["f-e1"], ["f-e1-2"]]);
  });
  it("refuses a title the backend wouldn't take and a dashboard that is full", () => {
    expect(
      withTile(empty, {
        ontologyId: "o1",
        evidenceId: "e1",
        title: "  ",
        query,
      }),
    ).toBeUndefined();
    const full = {
      v: 1 as const,
      tiles: Array.from({ length: 20 }, (_, i) => ({
        id: `t${i}`,
        title: "t",
        ontology_id: "o",
        load: { kind: "current" as const },
        query,
        visual: {},
      })),
      layout: { rows: Array.from({ length: 20 }, (_, i) => [`t${i}`]) },
    };
    expect(
      withTile(full, { ontologyId: "o1", evidenceId: "e1", title: "x", query }),
    ).toBeUndefined();
  });
});

describe("violationsSummary", () => {
  it("counts a violations read's breaks", () => {
    expect(
      violationsSummary({
        read: { violations: { constraint: "c" } },
        answer: { kind: "violations", total: 40 },
      }),
    ).toEqual({ constraint: "c", total: 40 });
    expect(
      violationsSummary({
        read: { violations: {} },
        answer: { kind: "violations", total: 0 },
      }),
    ).toEqual({ constraint: undefined, total: 0 });
  });
  it("is nothing for another read or a malformed answer", () => {
    expect(
      violationsSummary({
        read: { query: {} },
        answer: { kind: "violations", total: 1 },
      }),
    ).toBeUndefined();
    expect(
      violationsSummary({
        read: { violations: {} },
        answer: { kind: "query" },
      }),
    ).toBeUndefined();
    expect(
      violationsSummary({
        read: { violations: {} },
        answer: { kind: "violations", total: -1 },
      }),
    ).toBeUndefined();
    expect(
      violationsSummary({ read: { violations: {} }, answer: undefined }),
    ).toBeUndefined();
  });
});

describe("a tab with nothing under it", () => {
  it("says so when the ontology has findings elsewhere", () => {
    expect(
      emptiness({ enabled: true, hasLoad: true, shown: 0, elsewhere: true }),
    ).toEqual({ kind: "none_here" });
    expect(
      emptiness({ enabled: true, hasLoad: true, shown: 0, elsewhere: false }),
    ).toEqual({ kind: "before_first_run" });
  });
});

describe("a run whose model part was skipped", () => {
  const skipped = (agentReason: string): Run =>
    ok(
      parseFindingsPage({
        latestRun: run({
          status: "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED",
          skipped: [],
          agent: "FOUNDRY_FINDING_AGENT_STATE_SKIPPED",
          agentReason,
        }),
      }),
    ).latestRun!;
  it("says why when it gave a reason, and nothing when it gave none", () => {
    expect(runNote(skipped("No AI provider"), true)[0]!.text).toBe(
      "The model’s part was skipped: No AI provider",
    );
    expect(runNote(skipped(""), true)).toEqual([]);
    expect(runNote(skipped("slow"), false)[0]!.text).toBe(
      "Decisions need an AI provider that takes several calls at once; insights still appear.",
    );
  });
});

describe("a model left out for its provider", () => {
  it("adds the provider's reason after the fixed sentence", () => {
    const r = ok(
      parseFindingsPage({
        latestRun: run({
          agent: "FOUNDRY_FINDING_AGENT_STATE_PAUSED",
          status: "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED",
          skipped: [],
        }),
      }),
    ).latestRun!;
    expect(runNote(r, false, "No AI provider is set up.")[0]!.text).toBe(
      "Decisions need an AI provider that takes several calls at once; insights still appear. No AI provider is set up.",
    );
  });
});

describe("the palette group", () => {
  const load = decisionsShell.palette![0]!.load;
  it("lists the open findings of the ontology last opened, with where they stand", async () => {
    lastOpened.id = "o 1";
    call.mockResolvedValueOnce({ findings: [base(), lead()] });
    const items = await load("w1");
    expect(items).toEqual([
      {
        id: FP,
        title: "There are 412 rule breaks.",
        subtitle: "Insight · New",
        href: `/decisions/o%201/${FP}`,
      },
      {
        id: FP,
        title: "There are 412 rule breaks.",
        subtitle: "Lead · New",
        href: `/decisions/o%201/${FP}`,
      },
    ]);
    expect(call.mock.calls[0]![0]).toContain(
      "/ontologies/o%201/findings?status=FOUNDRY_FINDING_STATUS_NEW&status=FOUNDRY_FINDING_STATUS_ACKNOWLEDGED&status=FOUNDRY_FINDING_STATUS_ACCEPTED&status=FOUNDRY_FINDING_STATUS_STALE",
    );
  });
  it("lists nothing before an ontology was opened", async () => {
    lastOpened.id = "";
    expect(await load("w1")).toEqual([]);
    expect(call).not.toHaveBeenCalled();
  });
});
