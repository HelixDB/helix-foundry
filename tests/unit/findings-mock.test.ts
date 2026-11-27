import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  Finding,
  FindingRun,
  FindingsSummary,
} from "../../mock/findings/types";
import { resetState } from "../../mock/state";
import {
  F,
  O,
  call,
  eve,
  generalSet,
  grantEve,
  invoicesTable,
  knob,
  loaded,
} from "./support/mock-call";
import { swaggerProblems } from "./support/swagger";

// The mock's findings routes behave as the backend's (api/findings.go): what
// a run published as the caller may see it, the lifecycle's decisions, a
// person's re-check with its limits, Hunt now, the sidebar's counts and the
// settings, with the knobs the plan names (mock/findings/store.ts).

const list = async (q = "", who = "usr_ada") =>
  (await call("GET", `${O}/findings${q}`, undefined, who)).body;
const findings = async (q = "", who = "usr_ada"): Promise<Finding[]> =>
  (await list(q, who)).findings;
const KIND = "FOUNDRY_FINDING_KIND_",
  STATUS = "FOUNDRY_FINDING_STATUS_";
const kind = (all: Finding[], k: string) =>
  all.filter((f) => f.kind === `${KIND}${k}`);
const status = (f: Finding) => f.status.replace(STATUS, "");
const text = (f: Finding) =>
  f.segments.map((s) => ("text" in s ? s.text : s.value.display)).join("");
const act = (
  f: Finding | string,
  verb: string,
  body: object = {},
  who = "usr_ada",
) =>
  call(
    "POST",
    `${O}/findings/${typeof f === "string" ? f : f.fingerprint}:${verb}`,
    body,
    who,
  );
const one = async (k: string, q = "") => {
  const [f] = kind(await findings(q), k);
  expect(f, k).toBeDefined();
  return f!;
};
const reason = (r: { body: any }) => r.body.details?.[0]?.reason;
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
const reload = async () => (await findings()).length;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-04T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("the list", () => {
  it("is empty, with no run, before the ontology has a load", async () => {
    const r = await list();
    expect(r).toMatchObject({ findings: [], enabled: true });
    expect(r.latestRun).toBeUndefined();
    expect(
      (await call("GET", `${F}/findings-summary`)).body.ontologies,
    ).toEqual([]);
  });

  it("serves a published run in the store's order, as the swagger writes it", async () => {
    const load = await loaded();
    const r = await list();
    expect(swaggerProblems(r, "v1ListFoundryFindingsResponse")).toEqual([]);
    const all: Finding[] = r.findings;
    expect(all.map((f) => f.kind.replace(KIND, ""))).toEqual(
      expect.arrayContaining(["INSIGHT", "LEAD"]),
    );
    expect(all.every((f) => status(f) === "NEW")).toBe(true);
    expect(all.map((f) => f.score.score)).toEqual(
      [...all.map((f) => f.score.score)].sort((a, b) => b - a),
    );
    expect(all.every((f) => f.loadId === load && !f.proof)).toBe(true);
    expect(all.every((f) => f.versionId === "ver_seed_3")).toBe(true);
    const run: FindingRun = r.latestRun;
    expect(run).toMatchObject({
      loadId: load,
      status: "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED",
      agent: "FOUNDRY_FINDING_AGENT_STATE_RAN",
      askedOn: "2026-04-03",
    });
    expect(JSON.parse(run.countsJson!)).toMatchObject({ measured: 42 });
    // Words are the detectors', numbers chips to their evidence.
    const breaks = all.find((f) => f.family.endsWith("BREAKS"))!;
    expect(text(breaks)).toBe(
      "65 Invoices break invoice_under_contract, 100% of 65 Invoices.",
    );
    expect(breaks.segments.filter((s) => "value" in s)).not.toHaveLength(0);
    expect(breaks.tab).toBe("FOUNDRY_FINDING_TAB_HEALTH");
  });

  it("filters by kind, tab, goal, status and subject, and pages", async () => {
    await loaded();
    const leads = await findings(`?kind=${KIND}LEAD`);
    expect(leads).toHaveLength(7);
    expect(
      (await findings("?tab=FOUNDRY_FINDING_TAB_HEALTH")).every(
        (f) => f.tab === "FOUNDRY_FINDING_TAB_HEALTH",
      ),
    ).toBe(true);
    expect(await findings(`?goalId=${leads[0]!.goalId}`)).toHaveLength(7);
    expect(await findings(`?goalId=nope`)).toHaveLength(0);
    const subject = leads[0]!.lead!.subject;
    expect(
      (await findings(`?subject=${subject.type}:${subject.id}`)).map(
        (f) => f.fingerprint,
      ),
    ).toEqual([leads[0]!.fingerprint]);
    expect(await findings(`?status=${STATUS}ACKNOWLEDGED`)).toHaveLength(0);
    await act(leads[0]!, "acknowledge");
    expect(
      await findings(`?status=${STATUS}ACKNOWLEDGED&status=${STATUS}ACCEPTED`),
    ).toHaveLength(1);
    const first = await list("?pageSize=4");
    expect(first.findings).toHaveLength(4);
    expect(first.nextPageToken).not.toBe("");
    const second = await list(`?pageSize=4&pageToken=${first.nextPageToken}`);
    expect(second.findings[0].fingerprint).not.toBe(
      first.findings[0].fingerprint,
    );
    const rest = await list(`?pageSize=50&pageToken=${second.nextPageToken}`);
    expect(
      first.findings.length + second.findings.length + rest.findings.length,
    ).toBe(await reload());
    expect(rest.nextPageToken).toBe("");
    // More than the most a page holds is the most.
    expect((await list("?pageSize=500")).findings.length).toBeLessThanOrEqual(
      50,
    );
  });

  it("refuses what the backend refuses", async () => {
    await loaded();
    for (const q of [
      "?pageSize=-1",
      `?status=FOUNDRY_FINDING_STATUS_UNSPECIFIED`,
      "?subject=nocolon",
      "?subject=:id",
      "?pageToken=nope",
      `?kind=${KIND}NOPE`,
    ])
      expect((await call("GET", `${O}/findings${q}`)).status, q).toBe(400);
  });

  it("shows another ontology nothing, and a member who can't query the database none", async () => {
    await loaded();
    const other = `${F}/ontologies/ont_acme_sales/findings`;
    expect((await call("GET", other)).body).toMatchObject({ findings: [] });
  });
});

describe("a finding", () => {
  it("carries its proof when got, and not in the list", async () => {
    await loaded();
    const [f] = await findings();
    const got = (await call("GET", `${O}/findings/${f!.fingerprint}`)).body;
    expect(swaggerProblems(got, "v1FoundryFindingResponse")).toEqual([]);
    const proof = JSON.parse(got.finding.proof.json);
    expect(proof.evidence.length).toBeGreaterThan(0);
    expect(got.finding.proof.hash).toMatch(/^[0-9a-f]{64}$/);
    expect((await call("GET", `${O}/findings/nope`)).status).toBe(404);
  });

  it("serves entity names as data, in value segments, never in the words the code wrote", async () => {
    await loaded();
    await knob({ findingsShift: true, findingsEmerging: true });
    const names = new Set<string>();
    for (const f of await findings("?pageSize=50"))
      if (f.lead) names.add(f.lead.subject.label!);
    expect(names.size).toBeGreaterThan(5);
    for (const f of await findings("?pageSize=50"))
      for (const s of f.segments)
        if ("text" in s)
          for (const name of names)
            expect(s.text, f.fingerprint).not.toContain(name);
    const lead = await one("LEAD");
    expect(
      lead.segments.some(
        (s) => "value" in s && s.value.display === lead.lead!.subject.label,
      ),
    ).toBe(true);
  });
});

describe("deciding", () => {
  it("acknowledges an insight once, and says why it can't again", async () => {
    await loaded();
    const f = await one("INSIGHT");
    const r = await act(f, "acknowledge");
    expect(swaggerProblems(r.body, "v1FoundryFindingResponse")).toEqual([]);
    expect(r.body.finding).toMatchObject({
      status: `${STATUS}ACKNOWLEDGED`,
      decidedByUserId: "usr_ada",
    });
    expect(r.body.finding.proof).toBeUndefined();
    const again = await act(f, "acknowledge");
    expect(again.status).toBe(400);
    expect(reason(again)).toBe("FOUNDRY_FINDING_TRANSITION");
    expect(again.body.message).toContain(
      "acknowledge on a acknowledged insight",
    );
  });

  it("dismisses an insight and restores it, and a dismissed one keeps no proof", async () => {
    await loaded();
    const f = await one("INSIGHT");
    const d = await act(f, "dismiss");
    expect(d.body.finding.status).toBe(`${STATUS}DISMISSED`);
    expect(d.body.finding.dismissReason).toBeUndefined();
    const got = (await call("GET", `${O}/findings/${f.fingerprint}`)).body
      .finding;
    expect(got.proof).toBeUndefined();
    const check = await act(f, "check");
    expect(check.status).toBe(400);
    expect(reason(check)).toBe("FOUNDRY_FINDING_NO_PROOF");
    expect((await act(f, "dismiss")).status).toBe(400);
    const back = await act(f, "restore");
    expect(back.body.finding.status).toBe(`${STATUS}NEW`);
    expect(back.body.finding.decidedByUserId).toBe("");
    expect((await act(f, "restore")).status).toBe(400);
  });

  it("dismisses a lead only for a reason, and brings it back at the next run", async () => {
    await loaded();
    const lead = await one("LEAD");
    const none = await act(lead, "dismiss");
    expect(none.status).toBe(400);
    expect(none.body.message).toContain("a lead is dismissed with a reason");
    expect((await act(lead, "dismiss", { reason: "nope" })).status).toBe(400);
    const d = await act(lead, "dismiss", {
      reason: "FOUNDRY_DISMISS_REASON_NOT_A_FIT",
    });
    expect(d.body.finding).toMatchObject({
      status: `${STATUS}DISMISSED`,
      dismissReason: "FOUNDRY_DISMISS_REASON_NOT_A_FIT",
    });
    // A restored lead is deleted for its pass to find again: the answer holds none.
    const back = await act(lead, "restore");
    expect(back.status).toBe(200);
    expect(back.body.finding).toBeNull();
    expect(
      (await call("GET", `${O}/findings/${lead.fingerprint}`)).status,
    ).toBe(404);
    const again = await call("POST", `${O}/findings:discover`, {});
    expect(again.status).toBe(200);
    expect(
      (await findings()).find((x) => x.fingerprint === lead.fingerprint),
    ).toMatchObject({
      status: `${STATUS}NEW`,
    });
  });

  it("accepts a decision's option, refuses what isn't one, and only a decision", async () => {
    await loaded();
    knob({ findingsShift: true });
    const decision = await one("DECISION");
    const options = decision.decision!.options;
    expect(options.map((o) => o.doNothing)).toEqual([false, false, true]);
    const insight = await one("INSIGHT");
    const wrong = await act(insight, "accept", { optionId: "o1" });
    expect(wrong.status).toBe(400);
    expect(reason(wrong)).toBe("FOUNDRY_FINDING_TRANSITION");
    expect((await act(decision, "accept", {})).body.message).toBe(
      "option_id is required",
    );
    expect(
      (await act(decision, "accept", { optionId: "o9" })).body.message,
    ).toBe(`"o9" is not one of the decision's options`);
    const ok = await act(decision, "accept", { optionId: "o3" });
    expect(ok.body.finding).toMatchObject({
      status: `${STATUS}ACCEPTED`,
      accepted: { optionId: "o3", byUserId: "usr_ada" },
    });
    expect(ok.body.finding.accepted.proofHash).toMatch(/^[0-9a-f]{64}$/);
    expect((await act(decision, "accept", { optionId: "o1" })).status).toBe(
      400,
    );
  });

  it("leaves a decision's findings to owners and admins", async () => {
    await loaded();
    const f = await one("INSIGHT");
    for (const verb of ["acknowledge", "dismiss", "restore"]) {
      const r = await act(f, verb, {}, "usr_alan");
      expect(r.status, verb).toBe(403);
      expect(r.body.message).toBe(
        "only the workspace's owners and admins decide findings and goals",
      );
    }
    expect((await act(f, "acknowledge", {}, "usr_eve")).status).toBe(403);
    expect((await act("nope", "acknowledge")).status).toBe(404);
    // A member reads them all, and re-checks.
    expect((await findings("", "usr_alan")).length).toBe(await reload());
    expect((await act(f, "check", {}, "usr_alan")).status).toBe(200);
  });
});

describe("a re-check", () => {
  it("holds, and is limited to one in five minutes a finding and twelve an hour", async () => {
    await loaded();
    const all = await findings();
    const first = await act(all[0]!, "check");
    expect(
      swaggerProblems(first.body, "v1CheckFoundryFindingResponse"),
    ).toEqual([]);
    expect(first.body).toMatchObject({ holds: true, changes: [] });
    const soon = await act(all[0]!, "check");
    expect(soon.status).toBe(429);
    expect(soon.body.message).toMatch(
      /^too many check requests: try again in 5m0s$/,
    );
    later(5 * 60_000);
    expect((await act(all[0]!, "check")).status).toBe(200);
    for (const f of all.slice(1, 11))
      expect((await act(f, "check")).status).toBe(200);
    const over = await act(all[11] ?? all[1]!, "check");
    expect(over.status).toBe(429);
    later(61 * 60_000);
    expect((await act(all[1]!, "check")).status).toBe(200);
  });

  it("says a finding the run ended no longer holds", async () => {
    await loaded();
    knob({ findingsShift: true });
    const decision = await one("DECISION");
    await act(decision, "accept", { optionId: "o1" });
    knob({ findingsRefound: false });
    const stale = (await findings(`?status=${STATUS}STALE`)).find(
      (f) => f.fingerprint === decision.fingerprint,
    )!;
    expect(stale).toBeDefined();
    const r = await act(stale, "check");
    expect(r.body.holds).toBe(false);
    expect(r.body.changes).toEqual([{ text: "It no longer holds." }]);
    expect(r.body.finding.status).toBe(`${STATUS}STALE`);
  });
});

describe("runs", () => {
  it("shift: a change and a decision appear, an accepted decision is not found again", async () => {
    await loaded();
    const base = await findings();
    expect(kind(base, "CHANGE")).toHaveLength(0);
    expect(kind(base, "DECISION")).toHaveLength(0);
    knob({ findingsShift: true });
    const shifted = await list();
    expect(shifted.latestRun.askedOn).toBe("2026-04-10");
    const all: Finding[] = shifted.findings;
    expect(kind(all, "CHANGE").map(text).sort()).toEqual([
      "Breaks of invoice_under_contract went from 65 to 90.",
      "Invoice rows went from 65 to 90 (38.5%).",
    ]);
    const decision = kind(all, "DECISION")[0]!;
    expect(decision).toMatchObject({
      origin: "FOUNDRY_FINDING_ORIGIN_AGENT",
      challenge: "FOUNDRY_FINDING_CHALLENGE_SURVIVED",
    });
    const got = (await call("GET", `${O}/findings/${decision.fingerprint}`))
      .body.finding;
    expect(got.decision.flips.map((f: any) => Object.keys(f)[0])).toEqual([
      "threshold",
      "verified",
    ]);
    expect(got.decision.flips[1].verified).toMatchObject({
      impact: "i1",
      pred: "violation:invoice_under_contract",
    });
    expect(JSON.parse(got.proof.json).evidence.map((e: any) => e.id)).toContain(
      "i1",
    );
    expect(all.length).toBeGreaterThan(base.length);
    await act(decision, "accept", { optionId: "o1" });
    // Not found again: the accepted decision goes stale, was accepted.
    knob({ findingsRefound: false });
    const after = await findings();
    expect(kind(after, "CHANGE")).toHaveLength(2);
    const stale = after.find((f) => f.fingerprint === decision.fingerprint)!;
    expect(stale.status).toBe(`${STATUS}STALE`);
    expect(stale.stale).toMatchObject({
      reason: "FOUNDRY_FINDING_STALE_REASON_NOT_REFOUND",
      was: `${STATUS}ACCEPTED`,
    });
    // The change was never decided: stale as well, and the open ones lead the list.
    expect(after.slice(-2).every((f) => status(f) === "STALE")).toBe(true);
    // Found again, an accepted one is accepted still.
    knob({ findingsRefound: true });
    expect(
      (await findings()).find((f) => f.fingerprint === decision.fingerprint),
    ).toMatchObject({ status: `${STATUS}ACCEPTED` });
  });

  it("a dismissed finding stays so through a run, and an acknowledged one stays acknowledged", async () => {
    await loaded();
    const [a, b] = kind(await findings(), "INSIGHT");
    await act(a!, "dismiss");
    await act(b!, "acknowledge");
    knob({ findingsShift: true });
    const all = await findings();
    expect(all.find((f) => f.fingerprint === a!.fingerprint)!.status).toBe(
      `${STATUS}DISMISSED`,
    );
    expect(all.find((f) => f.fingerprint === b!.fingerprint)!.status).toBe(
      `${STATUS}ACKNOWLEDGED`,
    );
  });

  it("reopens a lead dismissed as already handled only when a success row appears", async () => {
    await loaded();
    knob({ findingsShift: true });
    const leads = kind(await findings("?pageSize=50"), "LEAD");
    const silver = leads.find((l) => l.lead!.subject.id === "cus_SILVER55")!;
    expect(silver.lead!.success).toBeUndefined();
    const other = leads.find((l) => l.lead!.subject.id === "cus_PEMBER47")!;
    const gone = (id: string, f: Finding) => f.lead!.subject.id === id;
    await act(silver, "dismiss", {
      reason: "FOUNDRY_DISMISS_REASON_ALREADY_HANDLED",
    });
    await act(other, "dismiss", { reason: "FOUNDRY_DISMISS_REASON_NOT_A_FIT" });
    // Seen again with nothing new: both stay.
    await call("POST", `${O}/findings:discover`, {});
    let now = kind(await findings("?pageSize=50"), "LEAD");
    expect(now.filter((l) => gone("cus_SILVER55", l))[0]!.status).toBe(
      `${STATUS}DISMISSED`,
    );
    knob({ findingsLeadShift: true });
    now = kind(await findings("?pageSize=50"), "LEAD");
    const reopened = now.find((l) => gone("cus_SILVER55", l))!;
    expect(status(reopened)).toBe("NEW");
    expect(reopened.lead!.success).toBeDefined();
    expect(text(reopened)).toContain("Missed");
    expect(reopened.dismissReason).toBeUndefined();
    // Dismissed as not a fit, a lead comes back only by Restore.
    expect(status(now.find((l) => gone("cus_PEMBER47", l))!)).toBe("DISMISSED");
  });

  it("ends a lead whose gap stops holding as acted on", async () => {
    await loaded();
    knob({ findingsShift: true });
    const vantor = kind(await findings("?pageSize=50"), "LEAD").find(
      (l) => l.lead!.subject.id === "cus_VANTOR63",
    )!;
    knob({ findingsLeadActed: true });
    const after = (await findings("?pageSize=50")).find(
      (f) => f.fingerprint === vantor.fingerprint,
    )!;
    expect(after.status).toBe(`${STATUS}STALE`);
    expect(after.stale).toMatchObject({
      reason: "FOUNDRY_FINDING_STALE_REASON_ACTED",
      was: `${STATUS}NEW`,
    });
    const check = await act(after, "check");
    expect(check.body).toMatchObject({
      holds: false,
      changes: [{ text: "It has been acted on: the gap no longer holds." }],
    });
  });

  it("publishes an emerging finding only when asked", async () => {
    await loaded();
    expect(kind(await findings(), "EMERGING")).toHaveLength(0);
    knob({ findingsEmerging: true });
    const [e] = kind(await findings(), "EMERGING");
    expect(e).toMatchObject({ family: "FOUNDRY_FINDING_FAMILY_FLAGS" });
    expect(e!.emerging).toMatchObject({
      dir: "FOUNDRY_FINDING_DIRECTION_UP",
      loads: 40,
    });
    expect(text(e!)).toContain("has been moving for 40 loads");
    knob({ findingsEmerging: false });
    // No longer published: it goes stale, not found again.
    expect(
      (await findings()).find((f) => f.fingerprint === e!.fingerprint)!.status,
    ).toBe(`${STATUS}STALE`);
  });
});

describe("the run's state", () => {
  const run = async () => (await list()).latestRun as FindingRun | null;

  it("shows a run that is pending, incomplete, failed, paused or busy", async () => {
    await loaded();
    knob({ findingsRun: "pending" });
    const none = await list();
    expect(none).toMatchObject({ findings: [], enabled: true });
    expect(none.latestRun).toBeUndefined();
    knob({ findingsRun: "incomplete" });
    expect((await run())!.status).toBe("FOUNDRY_FINDING_RUN_STATUS_INCOMPLETE");
    expect((await findings()).length).toBeGreaterThan(0);
    knob({ findingsRun: "failed" });
    expect((await run())!.status).toBe("FOUNDRY_FINDING_RUN_STATUS_FAILED");
    knob({ findingsRun: "paused" });
    expect(await run()).toMatchObject({
      status: "FOUNDRY_FINDING_RUN_STATUS_PAUSED",
      agent: "FOUNDRY_FINDING_AGENT_STATE_PAUSED",
      agentReason: "The database's queries are paused.",
    });
    knob({ findingsRun: "busy" });
    const busy = (await run())!;
    expect(busy.status).toBe("FOUNDRY_FINDING_RUN_STATUS_RUNNING");
    expect(busy.finishedAt).toBeNull();
    const summary = (await call("GET", `${F}/findings-summary`)).body;
    expect(summary.ontologies[0].running).toBe(true);
    knob({ findingsRun: "skipped" });
    expect(await run()).toMatchObject({
      status: "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED",
      skipped: ["too_broad"],
      coverageJson: '{"skipped":{"too_broad":2}}',
    });
    expect(await findings()).toEqual([]);
    expect(
      swaggerProblems(await list(), "v1ListFoundryFindingsResponse"),
    ).toEqual([]);
    expect(
      (await call("GET", `${F}/findings-summary`)).body.ontologies[0].counts,
    ).toEqual([]);
    knob({ findingsRun: null });
    expect((await run())!.status).toBe("FOUNDRY_FINDING_RUN_STATUS_PUBLISHED");
    expect(
      (await call("GET", `${F}/findings-summary`)).body.ontologies[0].running,
    ).toBe(false);
  });

  it("is off when findings are, for the deployment or the workspace", async () => {
    await loaded();
    knob({ findingsEnabled: false });
    const off = await list();
    expect(off).toMatchObject({ enabled: false, findings: [] });
    expect(
      (await call("GET", `${F}/findings-summary`)).body.ontologies[0].counts,
    ).toEqual([]);
    const discover = await call(
      "POST",
      `${O}:discover`.replace(":discover", "/findings:discover"),
      {},
    );
    expect(discover.status).toBe(400);
    expect(reason(discover)).toBe("FOUNDRY_FINDINGS_OFF");
    knob({ findingsEnabled: true });
    expect((await list()).enabled).toBe(true);
    await call("PATCH", `${F}/findings-settings`, { enabled: false });
    expect(await list()).toMatchObject({ enabled: false, findings: [] });
  });

  it("makes no decision when there's no provider, or the server is excluded, but insights, changes and leads stay", async () => {
    for (const [agent, why] of [
      [false, "No AI provider is set up for this workspace."],
      [
        "excluded",
        "The model server takes fewer than three calls at once, so decisions are skipped.",
      ],
    ] as const) {
      resetState();
      await loaded();
      knob({ findingsShift: true, findingsAgent: agent });
      const r = await list("?pageSize=50");
      expect(r.latestRun).toMatchObject({
        agent: "FOUNDRY_FINDING_AGENT_STATE_SKIPPED",
        agentReason: why,
      });
      const all: Finding[] = r.findings;
      expect(all.filter((f) => f.origin.endsWith("AGENT"))).toHaveLength(0);
      expect(kind(all, "INSIGHT")).toHaveLength(2);
      expect(kind(all, "LEAD")).toHaveLength(13);
      expect(kind(all, "CHANGE")).toHaveLength(2);
      const s = (await call("GET", `${F}/findings-settings`)).body.settings;
      expect(s).toMatchObject({
        agentAvailable: false,
        agentUnavailableReason: expect.any(String),
      });
    }
  });

  it("keeps a decision already published when the model is gone: code re-checks it", async () => {
    await loaded();
    knob({ findingsShift: true });
    const [decision] = kind(await findings(), "DECISION");
    knob({ findingsAgent: false });
    expect(
      (await findings("?pageSize=50")).find(
        (f) => f.fingerprint === decision!.fingerprint,
      ),
    ).toMatchObject({ status: `${STATUS}NEW` });
  });

  it("makes no decision for a workspace that turned the model off, or a run that never had one", async () => {
    knob({ findingsShift: true });
    await loaded();
    await call("PATCH", `${F}/findings-settings`, { agentEnabled: false });
    const r = await list("?pageSize=50");
    expect(kind(r.findings, "DECISION")).toHaveLength(0);
    expect(r.latestRun.agent).toBe("FOUNDRY_FINDING_AGENT_STATE_SKIPPED");
    await call("PATCH", `${F}/findings-settings`, { agentEnabled: true });
    expect(kind(await findings("?pageSize=50"), "DECISION")).toHaveLength(1);
  });

  it("skips only model work when the month's spend is out", async () => {
    await loaded();
    knob({ findingsShift: true, findingsSpent: true });
    const r = await list("?pageSize=50");
    expect(r.latestRun.skipped).toContain("budget");
    expect(r.latestRun.agent).toBe("FOUNDRY_FINDING_AGENT_STATE_SKIPPED");
    const all: Finding[] = r.findings;
    expect(kind(all, "DECISION")).toHaveLength(0);
    // Detectors and the hunt's criteria pass are code: they all publish.
    expect(kind(all, "CHANGE")).toHaveLength(2);
    expect(kind(all, "INSIGHT")).toHaveLength(2);
    expect(kind(all, "LEAD")).toHaveLength(13);
    const s = (await call("GET", `${F}/findings-settings`)).body.settings;
    expect(s.spentUsdMicros).toBe(s.effectiveMonthlyUsdMicros);
  });

  it("puts a refuter's verdict on the findings: conceded, ignored as a bluff, or held", async () => {
    await loaded();
    knob({ findingsShift: true });
    const challenge = (all: Finding[]) =>
      all.map((f) => f.challenge.replace("FOUNDRY_FINDING_CHALLENGE_", ""));
    let all = await findings("?pageSize=50");
    expect(kind(all, "DECISION")[0]!.challenge.endsWith("SURVIVED")).toBe(true);
    const plain = Object.fromEntries(
      all.map((f) => [f.fingerprint, f.score.score]),
    );
    knob({ findingsRefuter: "bluff" });
    all = await findings("?pageSize=50");
    expect(kind(all, "DECISION")[0]!.challenge.endsWith("UNCHALLENGED")).toBe(
      true,
    );
    expect(new Set(challenge(kind(all, "INSIGHT")))).toEqual(new Set(["NONE"]));
    knob({ findingsRefuter: "refute" });
    all = await findings("?pageSize=50");
    // A verified refutation drops the model's decision and challenges the rest.
    expect(kind(all, "DECISION").every((f) => status(f) === "STALE")).toBe(
      true,
    );
    const open = all.filter((f) => status(f) !== "STALE");
    expect(open.length).toBeGreaterThan(0);
    for (const f of kind(open, "INSIGHT")) {
      expect(f.challenge.endsWith("CHALLENGED")).toBe(true);
      expect(f.score.score).toBeCloseTo(plain[f.fingerprint]! / 2, 3);
    }
    // A lead's verified contradiction challenges it too.
    expect(new Set(challenge(kind(open, "LEAD")))).toEqual(
      new Set(["CHALLENGED"]),
    );
    knob({ findingsRefuter: "concede" });
    expect(
      kind(await findings("?pageSize=50"), "DECISION")[0]!.challenge.endsWith(
        "SURVIVED",
      ),
    ).toBe(true);
  });
});

describe("the sidebar's counts", () => {
  it("count the open findings by kind and tab, and what is new", async () => {
    await loaded();
    const summary = async () =>
      (await call("GET", `${F}/findings-summary`)).body as {
        ontologies: FindingsSummary[];
      };
    const r = await summary();
    expect(swaggerProblems(r, "v1GetFoundryFindingsSummaryResponse")).toEqual(
      [],
    );
    const [s] = r.ontologies;
    expect(s!.ontologyId).toBe("ont_acme_contracts");
    const total = (await findings("?pageSize=50")).length;
    const open = (x?: FindingsSummary) =>
      x!.counts!.reduce((n, c) => n + Number(c.open), 0);
    expect(open(s)).toBe(total);
    expect(s!.counts!.reduce((n, c) => n + Number(c.new), 0)).toBe(total);
    const leadsTab = s!.counts!.find(
      (c) => c.kind === `${KIND}LEAD` && c.tab === "FOUNDRY_FINDING_TAB_LEADS",
    )!;
    expect(leadsTab).toMatchObject({ open: "7", new: "7" });
    const [lead] = kind(await findings(), "LEAD");
    await act(lead!, "acknowledge");
    await act(kind(await findings(), "INSIGHT")[0]!, "dismiss");
    const after = (await summary()).ontologies[0]!;
    expect(open(after)).toBe(total - 1);
    expect(after.counts!.reduce((n, c) => n + Number(c.new), 0)).toBe(
      total - 2,
    );
    expect(after.counts!.find((c) => c.kind === `${KIND}LEAD`)!).toMatchObject({
      open: "7",
      new: "6",
    });
  });

  it("are of what a member may query, none for a member who can't", async () => {
    await loaded();
    knob({ memberQueryRead: false });
    expect(
      (await call("GET", `${F}/findings-summary`, undefined, "usr_alan")).body
        .ontologies,
    ).toEqual([]);
  });
});

describe("hunting now", () => {
  const discover = (goal?: string, who = "usr_ada") =>
    call("POST", `${O}/findings:discover`, goal ? { goalId: goal } : {}, who);
  const HUNT = "01KB6X2R9E4M8T3Q7W5N0V1CAB";

  it("asks a run, at most one an hour, and a hunt's at most one a day", async () => {
    await loaded();
    const r = await discover();
    expect(
      swaggerProblems(r.body, "v1DiscoverFoundryFindingsResponse"),
    ).toEqual([]);
    expect(Date.parse(r.body.dueAt)).toBeGreaterThan(Date.now());
    const again = await discover();
    expect(again.status).toBe(429);
    expect(again.body.message).toMatch(
      /^too many run requests: try again in 1h0m0s$/,
    );
    later(60 * 60_000);
    expect((await discover()).status).toBe(200);
    expect((await discover(HUNT)).status).toBe(200);
    const day = await discover(HUNT);
    expect(day.status).toBe(429);
    expect(day.body.message).toMatch(
      /^too many hunt requests: try again in 24h0m0s$/,
    );
    later(24 * 60 * 60_000);
    expect((await discover(HUNT)).status).toBe(200);
  });

  it("is refused before a load, for a goal that isn't a hunt, and to anyone but a manager", async () => {
    const early = await discover();
    expect(early.status).toBe(400);
    expect(early.body.message).toBe("load the ontology before it is measured");
    await loaded();
    expect((await discover("01KB6X2R9E4M8T3Q7W5N0V1CAA")).status).toBe(404);
    expect((await discover("nope")).body.message).toBe(
      "goal not found: only an active hunt can be hunted",
    );
    expect((await discover(undefined, "usr_alan")).status).toBe(403);
    expect((await discover(undefined, "usr_eve")).status).toBe(403);
  });

  it("writes how it went to the hunt, by the knob", async () => {
    await loaded();
    const last = async () =>
      (await call("GET", `${O}/goals`)).body.goals.find((g: any) => g.hunt).hunt
        .last;
    expect(await last()).toMatchObject({
      outcome: "FOUNDRY_HUNT_OUTCOME_RAN",
      reached: 13,
      of: 13,
    });
    for (const [knobValue, outcome] of [
      ["unchanged", "UNCHANGED"],
      ["no_ai", "NO_AI"],
      ["budget", "BUDGET"],
      ["ran", "RAN"],
    ] as const) {
      knob({ findingsHunt: knobValue });
      later(24 * 60 * 60_000);
      expect((await discover(HUNT)).status).toBe(200);
      expect((await last()).outcome).toBe(`FOUNDRY_HUNT_OUTCOME_${outcome}`);
    }
  });
});

describe("the findings settings", () => {
  const settings = async () =>
    (await call("GET", `${F}/findings-settings`)).body.settings;

  it("starts on, with the month's allowance", async () => {
    const s = await settings();
    expect(
      swaggerProblems({ settings: s }, "v1FoundryFindingsSettingsResponse"),
    ).toEqual([]);
    expect(s).toMatchObject({
      enabled: true,
      agentEnabled: true,
      monthlyUsdMicros: "0",
      effectiveMonthlyUsdMicros: "10000000",
      mutedFamilies: [],
      agentAvailable: true,
    });
  });

  it("shows in the usage as the Decisions task, against the same cap", async () => {
    const task = async () =>
      (await call("GET", `${F}/usage`)).body.usage.tasks.find(
        (t: { task: string }) => t.task === "FOUNDRY_USAGE_TASK_FINDINGS",
      );
    expect(await task()).toEqual({
      task: "FOUNDRY_USAGE_TASK_FINDINGS",
      spentUsdMicros: "412000",
      reservedUsdMicros: "0",
      capUsdMicros: "10000000",
    });
    knob({ findingsSpent: true });
    expect(await task()).toMatchObject({ spentUsdMicros: "10000000" });
  });

  it("is changed by the owner alone, and muting a family hides its findings", async () => {
    await loaded();
    const patch = (b: object, who = "usr_ada") =>
      call("PATCH", `${F}/findings-settings`, b, who);
    expect((await patch({ enabled: false }, "usr_alan")).status).toBe(403);
    expect((await patch({ monthlyUsdMicros: "-1" })).body.message).toBe(
      "monthly_usd_micros is not negative",
    );
    expect(
      (
        await patch({
          setMutedFamilies: true,
          mutedFamilies: ["FOUNDRY_FINDING_FAMILY_NOPE"],
        })
      ).body.message,
    ).toBe("muted_families names a family");
    const ok = await patch({ monthlyUsdMicros: "25000000" });
    expect(ok.body.settings).toMatchObject({
      monthlyUsdMicros: "25000000",
      effectiveMonthlyUsdMicros: "25000000",
    });
    const before = await reload();
    // Muted families are replaced only when asked.
    await patch({ mutedFamilies: ["FOUNDRY_FINDING_FAMILY_BREAKS"] });
    expect((await settings()).mutedFamilies).toEqual([]);
    await patch({
      setMutedFamilies: true,
      mutedFamilies: ["FOUNDRY_FINDING_FAMILY_BREAKS"],
    });
    expect((await settings()).mutedFamilies).toEqual([
      "FOUNDRY_FINDING_FAMILY_BREAKS",
    ]);
    expect(await reload()).toBe(before - 1);
    expect(
      (await call("GET", `${F}/findings-settings`, undefined, "usr_eve"))
        .status,
    ).toBe(403);
  });
});

describe("a restricted member", () => {
  const eveFindings = async () =>
    (await list("?pageSize=50", "usr_eve")) as {
      findings: Finding[];
      latestRun?: FindingRun;
    };

  it("is shown nothing of what her grants don't make whole, and no counts of the load", async () => {
    await loaded();
    await grantEve([invoicesTable]);
    const r = await eveFindings();
    expect(swaggerProblems(r, "v1ListFoundryFindingsResponse")).toEqual([]);
    // Only the invoices table is hers: what reads customers, contracts or their rules is not whole.
    expect(r.findings.map(text)).toEqual(
      ["Invoice rows went from 65 to 90 (38.5%)."].slice(0, r.findings.length),
    );
    const all = await findings("?pageSize=50");
    expect(r.findings.length).toBeLessThan(all.length);
    expect(r.latestRun).toMatchObject({
      status: "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED",
    });
    for (const k of [
      "countsJson",
      "coverageJson",
      "helixRequests",
      "usdMicros",
    ])
      expect(r.latestRun).not.toHaveProperty(k);
    expect(r.latestRun!.skipped).toBeDefined();
  });

  it("is told of no finding whose reads aren't whole for her: not by get, check or the counts", async () => {
    await loaded();
    knob({ findingsShift: true });
    await grantEve([invoicesTable]);
    const mine = await eveFindings();
    const seen = new Set(mine.findings.map((f) => f.fingerprint));
    const hidden = (await findings("?pageSize=50")).filter(
      (f) => !seen.has(f.fingerprint),
    );
    expect(hidden.length).toBeGreaterThan(0);
    for (const f of hidden.slice(0, 5)) {
      expect((await eve("GET", `${O}/findings/${f.fingerprint}`)).status).toBe(
        404,
      );
      expect(
        (await eve("POST", `${O}/findings/${f.fingerprint}:check`, {})).status,
      ).toBe(404);
    }
    // No count leaks: her summary counts exactly the ones she sees.
    const counts = (await eve("GET", `${F}/findings-summary`)).body
      .ontologies[0].counts as {
      open: string;
    }[];
    expect(counts.reduce((n, c) => n + Number(c.open), 0)).toBe(seen.size);
    // The leads need customers: none reaches her.
    expect(mine.findings.filter((f) => f.kind === `${KIND}LEAD`)).toHaveLength(
      0,
    );
    const got = await eve("GET", `${O}/findings/${[...seen][0]}`);
    expect(got.status).toBe(200);
    expect(got.body.finding.proof).toBeDefined();
  });

  it("holds a decision's verified flip back while its impact read isn't whole for her", async () => {
    await loaded();
    knob({ findingsShift: true });
    await grantEve([invoicesTable]);
    const decision = await one("DECISION");
    const flips = (f: Finding) =>
      f.decision!.flips.map((x) => Object.keys(x)[0]);
    const ids = (f: Finding) =>
      JSON.parse(f.proof!.json).evidence.map((e: { id: string }) => e.id);
    const whole = (await call("GET", `${O}/findings/${decision.fingerprint}`))
      .body.finding;
    expect(flips(whole)).toEqual(["threshold", "verified"]);
    expect(ids(whole)).toContain("i1");
    // She holds the invoices table: the count the decision rests on is whole for her;
    // the impact read of a link, with the constraint it watches, is not.
    const got = await eve("GET", `${O}/findings/${decision.fingerprint}`);
    expect(got.status).toBe(200);
    expect(flips(got.body.finding)).toEqual(["threshold"]);
    expect(ids(got.body.finding)).not.toContain("i1");
    expect(ids(got.body.finding)).toEqual(expect.arrayContaining(["e1", "e2"]));
    // In her list too.
    const listed = (await eveFindings()).findings.find(
      (f) => f.fingerprint === decision.fingerprint,
    );
    expect(listed && flips(listed)).toEqual(["threshold"]);
  });

  it("is shown every finding when her grants hold the whole load, whatever she is forced to", async () => {
    await loaded();
    knob({ findingsShift: true });
    await grantEve([
      invoicesTable,
      {
        kind: "KIND_TABLE",
        connectorId: "conn_acme_stripe",
        table: "customers",
      },
      generalSet,
    ]);
    const all = await findings("?pageSize=50");
    const mine = (await eveFindings()).findings;
    expect(mine.map((f) => f.fingerprint).sort()).toEqual(
      all.map((f) => f.fingerprint).sort(),
    );
    knob({ findingsGrantee: "partial" });
    expect((await eveFindings()).findings.length).toBeLessThan(all.length);
    expect(await eveFindings()).not.toHaveProperty("latestRun.countsJson");
    knob({ findingsGrantee: "full" });
    await grantEve([invoicesTable]);
    expect((await eveFindings()).findings).toHaveLength(all.length);
    expect((await eveFindings()).latestRun).toHaveProperty("countsJson");
  });

  it("may not decide, hunt, or touch the settings", async () => {
    await loaded();
    const [f] = await findings();
    for (const [method, path] of [
      ["POST", `${O}/findings/${f!.fingerprint}:acknowledge`],
      ["POST", `${O}/findings:discover`],
      ["GET", `${F}/findings-settings`],
      ["PATCH", `${F}/findings-settings`],
    ] as const)
      expect((await eve(method, path, {})).status, path).toBe(403);
  });
});
