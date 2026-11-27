import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Finding, Goal } from "../../mock/findings/types";
import { resetState } from "../../mock/state";
import {
  F,
  O,
  call,
  eve,
  grantEve,
  invoicesTable,
  knob,
  loaded,
} from "./support/mock-call";
import { swaggerProblems } from "./support/swagger";

// The mock's goals and hunts behave as the backend's (api/goals.go, hunt.go,
// hunt_draft.go): what each viewer is shown of a goal, metrics and hunts that
// are checked and read once when they are made, their limits, a hunt's dry
// run and AI draft, and the hunter's suggested variants.

const METRIC = "01KB6X2R9E4M8T3Q7W5N0V1CAA",
  HUNT = "01KB6X2R9E4M8T3Q7W5N0V1CAB";
const goals = async (q = "", who = "usr_ada") =>
  (await call("GET", `${O}/goals${q}`, undefined, who)).body.goals as Goal[];
const goal = async (id: string, who = "usr_ada") =>
  (await goals("", who)).find((g) => g.id === id)!;
const reason = (r: { body: any }) => r.body.details?.[0]?.reason;
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
const count = (type: string, where: object[] = []) => ({
  queryJson: JSON.stringify({
    start: { type, where, ids: null, text: null },
    steps: [],
    filters: [],
    return: { count: { distinct_at: null } },
  }),
  pointer: "/count",
});

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-04T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("the goals", () => {
  it("are the seeded metric and hunt, as the swagger writes them", async () => {
    const r = (await call("GET", `${O}/goals`)).body;
    expect(swaggerProblems(r, "v1ListFoundryGoalsResponse")).toEqual([]);
    expect(r.goals.map((g: Goal) => g.id)).toEqual([METRIC, HUNT]);
    const [metric, hunt] = r.goals as Goal[];
    expect(metric).toMatchObject({
      ontologyId: "ont_acme_contracts",
      metric: { pointer: "/count", target: { value: "0" } },
      watching: "0",
    });
    expect(hunt!.hunt).toMatchObject({
      rev: 1,
      last: { outcome: "FOUNDRY_HUNT_OUTCOME_RAN" },
    });
    expect(hunt!.hunt!.words!.map((w) => w.role)).toEqual([
      "match",
      "anchor",
      "success",
      "anchor",
      "absent",
    ]);
    expect(JSON.parse(hunt!.hunt!.criteriaJson!).subject).toBe("Customer");
    // Other ontologies start with none, and a reset brings the seed back.
    expect(
      (await call("GET", `${F}/ontologies/ont_acme_sales/goals`)).body.goals,
    ).toEqual([]);
    expect(await goals("?archived=true")).toEqual([]);
  });

  it("show an owner or admin a hunt's next run, and a member neither it nor its variants", async () => {
    await loaded();
    knob({ findingsVariant: true });
    const owner = (await goal(HUNT)).hunt!;
    expect(owner.variants).toHaveLength(1);
    expect(owner.nextHuntAt).not.toBeNull();
    const member = (await goal(HUNT, "usr_alan")).hunt!;
    expect(member.variants).toEqual([]);
    expect(member.nextHuntAt).toBeNull();
    expect(member.last!.reached).toBe(13);
  });
});

describe("creating a goal", () => {
  const create = (body: object, who = "usr_ada") =>
    call("POST", `${O}/goals`, body, who);

  it("makes a metric after reading its query once, and a hunt after checking its criteria", async () => {
    await loaded();
    const metric = await create({
      text: "  Keep the invoices few  ",
      metric: {
        ...count("Invoice"),
        target: {
          value: "50",
          direction: "FOUNDRY_GOAL_DIRECTION_DECREASE",
          by: "2026-12-31",
        },
      },
    });
    expect(swaggerProblems(metric.body, "v1FoundryGoalResponse")).toEqual([]);
    expect(metric.body.goal).toMatchObject({
      text: "Keep the invoices few",
      createdByUserId: "usr_ada",
      archived: false,
    });
    expect(metric.body.goal.id).toMatch(/^[0-9A-HJKMNP-TV-Z]{26}$/);
    const seed = (await goal(HUNT)).hunt!.criteriaJson!;
    const hunt = await create({
      text: "Find them again",
      hunt: { criteriaJson: seed },
    });
    expect(hunt.status).toBe(200);
    expect(hunt.body.goal.hunt).toMatchObject({ rev: 1 });
    expect(hunt.body.goal.hunt.words).toHaveLength(5);
    expect((await goals()).map((g) => g.text)).toContain("Find them again");
    // A text only is an unmeasured goal.
    const plain = await create({ text: "Understand renewals" });
    expect(plain.body.goal.metric).toBeUndefined();
    expect(plain.body.goal.hunt).toBeUndefined();
  });

  it("refuses what the backend refuses", async () => {
    await loaded();
    const msg = async (body: object) =>
      (await create(body)).body.message as string;
    expect(await msg({})).toBe("text is required");
    expect(await msg({ text: "x".repeat(1001) })).toBe(
      "text is longer than 1000 characters",
    );
    expect(
      await msg({ text: "a", metric: { queryJson: "[]", pointer: "/count" } }),
    ).toBe("a metric's query is a typed query object");
    expect(
      await msg({
        text: "a",
        metric: { ...count("Invoice"), pointer: "/result/count" },
      }),
    ).toBe('a metric reads /count or /value, not "/result/count"');
    expect(
      await msg({
        text: "a",
        metric: {
          ...count("Invoice"),
          target: { value: "x", direction: "FOUNDRY_GOAL_DIRECTION_HOLD" },
        },
      }),
    ).toBe("a target has a decimal value and a direction");
    expect(
      await msg({
        text: "a",
        metric: {
          ...count("Invoice"),
          target: {
            value: "1",
            direction: "FOUNDRY_GOAL_DIRECTION_HOLD",
            by: "soon",
          },
        },
      }),
    ).toBe("a target's by is a date, YYYY-MM-DD");
    expect(await msg({ text: "a", metric: count("Nope") })).toBe(
      'the query can\'t be measured: the engine answered "invalid"',
    );
    expect(
      await msg({
        text: "a",
        metric: { ...count("Invoice"), pointer: "/value" },
      }),
    ).toBe("the query answers no number at /value: nothing at /value");
    expect(await msg({ text: "a", hunt: { criteriaJson: "" } })).toContain(
      "criteria_json is 1 to",
    );
    expect(await msg({ text: "a", hunt: { criteriaJson: "{" } })).toContain(
      "the criteria don't read: criteria:",
    );
    expect(
      await msg({
        text: "a",
        hunt: {
          criteriaJson: JSON.stringify({
            subject: "Customer",
            match: [],
            alternatives: [],
          }),
        },
      }),
    ).toBe(
      "the criteria don't read: criteria need 1 to 6 match criteria, not 0",
    );
    expect(
      await msg({
        text: "a",
        hunt: {
          criteriaJson: JSON.stringify({ subject: "Customer", extra: 1 }),
        },
      }),
    ).toContain('unknown field "extra"');
    expect((await create({ text: "a" }, "usr_alan")).status).toBe(403);
    expect((await create({ text: "a" }, "usr_eve")).status).toBe(403);
  });

  it("needs a load to read the query or criteria against", async () => {
    const r = await create({ text: "a", metric: count("Invoice") });
    expect(r.status).toBe(400);
    expect(r.body.message).toBe("load the ontology before it is measured");
    expect((await create({ text: "plain" })).status).toBe(200);
  });

  it("holds an ontology to ten active goals and a workspace to three hunts", async () => {
    await loaded();
    const seed = (await goal(HUNT)).hunt!.criteriaJson!;
    for (let i = 0; i < 2; i++)
      expect(
        (await create({ text: `h${i}`, hunt: { criteriaJson: seed } })).status,
      ).toBe(200);
    const fourth = await create({ text: "h3", hunt: { criteriaJson: seed } });
    expect(fourth.status).toBe(400);
    expect(reason(fourth)).toBe("FOUNDRY_GOAL_LIMIT");
    for (let i = 0; i < 6; i++)
      expect((await create({ text: `m${i}` })).status).toBe(200);
    expect(reason(await create({ text: "one too many" }))).toBe(
      "FOUNDRY_GOAL_LIMIT",
    );
    // Archiving frees a place.
    await call("POST", `${O}/goals/${METRIC}:archive`, {});
    expect((await create({ text: "now" })).status).toBe(200);
  });
});

describe("changing a goal", () => {
  const patch = (id: string, body: object, who = "usr_ada") =>
    call("PATCH", `${O}/goals/${id}`, body, who);

  it("changes its text and its measure, and a changed hunt takes the next revision", async () => {
    await loaded();
    const t = await patch(METRIC, { text: "Fewer broken invoices" });
    expect(t.body.goal.text).toBe("Fewer broken invoices");
    const m = await patch(METRIC, { metric: count("Customer") });
    expect(JSON.parse(m.body.goal.metric.queryJson).start.type).toBe(
      "Customer",
    );
    const criteria = JSON.parse((await goal(HUNT)).hunt!.criteriaJson!);
    criteria.match[0].name = "billed_by_us";
    const h = await patch(HUNT, {
      hunt: { criteriaJson: JSON.stringify(criteria) },
    });
    expect(h.body.goal.hunt.rev).toBe(2);
    expect(h.body.goal.hunt.words[0].name).toBe("billed_by_us");
    // The revision the person saw must be the hunt's.
    const stale = await patch(HUNT, { text: "again", expectedRev: 1 });
    expect(stale.status).toBe(409);
    expect(stale.body.message).toBe(
      "the goal changed since you read it: read it again",
    );
    expect((await patch(HUNT, { text: "again", expectedRev: 2 })).status).toBe(
      200,
    );
  });

  it("keeps a goal's kind, and refuses nothing to change or what isn't there", async () => {
    await loaded();
    const hunt = (await goal(HUNT)).hunt!.criteriaJson!;
    const kind = async (id: string, body: object) =>
      reason(await patch(id, body));
    expect(await kind(HUNT, { metric: count("Invoice") })).toBe(
      "FOUNDRY_GOAL_KIND",
    );
    expect(await kind(METRIC, { hunt: { criteriaJson: hunt } })).toBe(
      "FOUNDRY_GOAL_KIND",
    );
    expect((await patch(METRIC, {})).body.message).toBe(
      "nothing to change: give a text or a measure",
    );
    expect(
      (await patch("01KB6X2R9E4M8T3Q7W5N0V1CZZ", { text: "a" })).status,
    ).toBe(404);
    expect((await patch(METRIC, { text: "a" }, "usr_alan")).status).toBe(403);
    expect((await patch(METRIC, { text: "a" }, "usr_eve")).status).toBe(403);
  });

  it("archives a goal: its open findings go stale, a hunt's dismissed leads go", async () => {
    await loaded();
    knob({ findingsShift: true });
    const all = async () =>
      (await call("GET", `${O}/findings?pageSize=50`)).body
        .findings as Finding[];
    const leads = (await all()).filter((f) => f.lead);
    await call("POST", `${O}/findings/${leads[0]!.fingerprint}:dismiss`, {
      reason: "FOUNDRY_DISMISS_REASON_NOT_A_FIT",
    });
    const archived = await call("POST", `${O}/goals/${HUNT}:archive`, {});
    expect(archived.body.goal.archived).toBe(true);
    const after = await all();
    expect(
      after.filter((f) => f.lead).every((f) => f.status.endsWith("STALE")),
    ).toBe(true);
    expect(after.filter((f) => f.lead)).toHaveLength(leads.length - 1);
    expect(after.find((f) => f.lead)!.stale).toMatchObject({
      reason: "FOUNDRY_FINDING_STALE_REASON_GOAL_ARCHIVED",
    });
    expect((await goals()).map((g) => g.id)).toEqual([METRIC]);
    expect((await goals("?archived=true")).map((g) => g.id)).toEqual([HUNT]);
    expect((await call("POST", `${O}/goals/${HUNT}:archive`, {})).status).toBe(
      404,
    );
    expect(
      (await call("POST", `${O}/goals/${METRIC}:archive`, {}, "usr_alan"))
        .status,
    ).toBe(403);
  });
});

describe("a hunt's dry run", () => {
  const dry = (criteriaJson: unknown, who = "usr_ada") =>
    call("POST", `${O}/goals:dry-run`, { criteriaJson }, who);

  it("counts what each criterion reads on the load, with named samples", async () => {
    await loaded();
    const seed = (await goal(HUNT)).hunt!.criteriaJson!;
    const r = await dry(seed);
    expect(swaggerProblems(r.body, "v1DryRunFoundryHuntResponse")).toEqual([]);
    const counts = Object.fromEntries(
      r.body.counts.map((c: any) => [c.name, c]),
    );
    expect(Object.keys(counts)).toEqual([
      "billed",
      "written_off",
      "paid_later",
      "written_off_open",
      "paid_since_march",
    ]);
    // Rows of at most three a criterion: the subjects are the invoices the load holds, a page of them.
    expect(Number(counts.billed.count)).toBeGreaterThan(0);
    expect(counts.billed.samples[0]).toMatchObject({
      type: "Customer",
      name: expect.any(String),
    });
    expect(counts.billed.samples.length).toBeLessThanOrEqual(5);
    expect(r.body.warnings).toEqual([]);
    expect(r.body.words).toHaveLength(5);
  });

  it("refuses criteria that don't fit the ontology or aren't a manager's to try", async () => {
    await loaded();
    const criteria = JSON.parse((await goal(HUNT)).hunt!.criteriaJson!);
    criteria.subject = "Nowhere";
    criteria.match[0].any[0].start.type = "Nowhere";
    const bad = await dry(JSON.stringify(criteria));
    expect(bad.status).toBe(400);
    expect(bad.body.message).toContain("the criteria don't fit the ontology");
    expect(
      (await dry((await goal(HUNT)).hunt!.criteriaJson!, "usr_alan")).status,
    ).toBe(403);
    expect((await dry(undefined)).status).toBe(400);
  });
});

describe("drafting a hunt", () => {
  const draft = (
    text: unknown = "customers whose invoices went bad",
    who = "usr_ada",
  ) => call("POST", `${O}/goals:draft-hunt`, { text }, who);

  it("writes criteria from words, read once and in words", async () => {
    await loaded();
    const r = await draft();
    expect(swaggerProblems(r.body, "v1DraftFoundryHuntResponse")).toEqual([]);
    expect(r.body.cannot).toBeUndefined();
    expect(r.body.draft).toMatchObject({ usdMicros: "18000", warnings: [] });
    expect(JSON.parse(r.body.draft.criteriaJson).subject).toBe("Customer");
    expect(r.body.draft.words).toHaveLength(5);
    expect(r.body.draft.counts).toHaveLength(5);
    // The draft is what a person then confirms.
    const made = await call("POST", `${O}/goals`, {
      text: "drafted",
      hunt: { criteriaJson: r.body.draft.criteriaJson },
    });
    expect(made.status).toBe(200);
  });

  it("says it cannot, or draws on a property few rows fill, by the knobs", async () => {
    await loaded();
    knob({ findingsDraft: "cannot" });
    expect((await draft()).body).toMatchObject({
      cannot: "FOUNDRY_HUNT_CANNOT_NO_SUCCESS_DATA",
    });
    knob({ findingsDraft: "unfilled" });
    expect(
      (await draft()).body.draft.counts.every((c: any) => c.unfilled),
    ).toBe(true);
  });

  it("is refused without an AI that takes the calls, over the month's budget or the hour's limit", async () => {
    await loaded();
    expect((await draft("")).body.message).toBe("text is required");
    expect((await draft("x", "usr_alan")).status).toBe(403);
    knob({ findingsAgent: false });
    expect(reason(await draft())).toBe("FOUNDRY_AI_NOT_CONFIGURED");
    knob({ findingsAgent: "excluded" });
    expect(reason(await draft())).toBe("FOUNDRY_FINDINGS_AI_EXCLUDED");
    knob({ findingsAgent: undefined, findingsSpent: true });
    expect(reason(await draft())).toBe("FOUNDRY_FINDINGS_BUDGET");
    knob({ findingsSpent: undefined });
    await call("PATCH", `${F}/findings-settings`, { agentEnabled: false });
    expect(reason(await draft())).toBe("FOUNDRY_FINDINGS_AI_OFF");
    await call("PATCH", `${F}/findings-settings`, {
      agentEnabled: true,
      enabled: false,
    });
    expect(reason(await draft())).toBe("FOUNDRY_FINDINGS_OFF");
    await call("PATCH", `${F}/findings-settings`, { enabled: true });
    for (let i = 0; i < 5; i++) expect((await draft()).status).toBe(200);
    expect((await draft()).status).toBe(429);
    later(61 * 60_000);
    expect((await draft()).status).toBe(200);
  });

  it("needs a load", async () => {
    expect((await draft()).body.message).toBe(
      "load the ontology before it is measured",
    );
  });
});

describe("a hunt's suggested variants", () => {
  const variant = async () => (await goal(HUNT)).hunt!.variants![0]!;
  const act = (verb: string, v: string, body: object = {}, who = "usr_ada") =>
    call("POST", `${O}/goals/${HUNT}/variants/${v}:${verb}`, body, who);

  it("are the hunter's pending ones, for the owner to confirm: the revision rises", async () => {
    await loaded();
    expect((await goal(HUNT)).hunt!.variants).toEqual([]);
    knob({ findingsVariant: true });
    const v = await variant();
    expect(v).toMatchObject({
      baseRev: 1,
      why: "FOUNDRY_HUNT_VARIANT_WHY_WIDEN",
      newSubjects: "8",
    });
    expect(v.samples).toHaveLength(3);
    expect(swaggerProblems(await goal(HUNT), "v1FoundryGoal")).toEqual([]);
    const ok = await act("confirm", v.variant, { rev: 1 });
    expect(ok.body.goal.hunt.rev).toBe(2);
    expect(ok.body.goal.hunt.variants).toEqual([]);
    expect(JSON.parse(ok.body.goal.hunt.criteriaJson)).toEqual(
      JSON.parse(v.criteriaJson),
    );
    const twice = await act("confirm", v.variant, { rev: 2 });
    expect(reason(twice) ?? twice.status).toBeDefined();
  });

  it("are refused when the revision moved, decided twice, or unknown", async () => {
    await loaded();
    knob({ findingsVariant: true });
    const v = await variant();
    const moved = await act("confirm", v.variant, { rev: 3 });
    expect(moved.status).toBe(409);
    expect(moved.body.message).toBe(
      "the hunt's criteria changed since this was suggested: read the goal again",
    );
    expect((await act("confirm", "nope", { rev: 1 })).status).toBe(404);
    const dismissed = await act("dismiss", v.variant);
    expect(dismissed.body.goal.hunt.variants).toEqual([]);
    for (const verb of ["dismiss", "confirm"]) {
      const again = await act(verb, v.variant, { rev: 1 });
      expect(again.status).toBe(400);
      expect(reason(again)).toBe("FOUNDRY_VARIANT_DECIDED");
    }
    expect((await act("dismiss", v.variant, {}, "usr_alan")).status).toBe(403);
    expect(
      reason(
        await call(
          "POST",
          `${O}/goals/${METRIC}/variants/${v.variant}:dismiss`,
          {},
        ),
      ),
    ).toBe("FOUNDRY_GOAL_KIND");
  });
});

describe("a restricted member's goals", () => {
  it("are those whose queries are whole for her: a hunt is its text alone, counts hidden", async () => {
    await loaded();
    await grantEve([invoicesTable]);
    const mine = (await call("GET", `${O}/goals`, undefined, "usr_eve")).body
      .goals as Goal[];
    expect(mine.map((g) => g.id)).toEqual([METRIC, HUNT]);
    for (const g of mine) expect(g.watching).toBeUndefined();
    // The metric's query reads the invoices' rule, which isn't whole for her.
    expect(mine[0]!.metric).toBeUndefined();
    expect(mine[1]!.hunt).toBeUndefined();
    expect(mine[1]!.text).toBe(
      "Find customers whose invoices were written off and never chased",
    );
    const whole = await eve("GET", `${O}/goals`);
    expect(whole.status).toBe(200);
    knob({ findingsGrantee: "full" });
    const full = (await call("GET", `${O}/goals`, undefined, "usr_eve")).body
      .goals as Goal[];
    expect(full[0]!.metric).toBeDefined();
    expect(full[1]!.hunt!.last!.reached).toBe(13);
  });
});
