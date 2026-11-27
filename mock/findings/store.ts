import { readFileSync } from "node:fs";
import { now } from "../http";
import { config, onReset } from "../state";
import type {
  Finding,
  FindingFamily,
  FindingRun,
  FindingStaleReason,
  Goal,
  HuntVariant,
} from "./types";
import {
  next,
  BadTransition,
  type DismissReasonName,
  type Event,
  type FindingKindName,
  type OpenStatus,
  type Status,
  type Target,
} from "./lifecycle";

// Decision discovery's mock state: what a findings run published, which the
// generated golden (backend/findings/testdata/mock/findings.json, written by
// `go test ./findings -run TestMockGolden -update`) holds per knob state, and
// what people did to it since. A knob change is a run: the new state's set is
// applied to the findings with the lifecycle (./lifecycle.ts, findings.Next),
// so dismissals reopen, accepted decisions go stale and leads are acted on as
// the backend would have them.
//
// Knobs (POST /__mock/config), all cleared by a reset:
//  findingsEnabled: false   the deployment's findings switch is off
//  findingsRun              the latest run: "pending" (none yet, nothing
//                           shown), "incomplete", "failed", "paused", "busy",
//                           "skipped" (published, every type too broad to measure: nothing found)
//  findingsShift: true      the next load: a change and a decision appear
//  findingsRefound: false   with the shift, they are not found again
//  findingsAgent            false (no AI provider) | "excluded" (a model
//                           server too slow): no decisions, insights and leads stay
//  findingsRefuter          "concede" | "refute" (a verified refutation drops
//                           model findings and challenges the rest) | "bluff"
//  findingsSpent: true      the month's allowance is spent: model work skipped
//  findingsGrantee          "full" | "partial": how a restricted caller reaches the load
//  findingsDraft            "cannot" | "unfilled": a hunt draft's refusal or caveat
//  findingsHunt             "ran" | "unchanged" | "no_ai" | "budget": a hunt's outcome
//  findingsLeadShift: true  a success row dated after a dismissal
//  findingsLeadActed: true  a lead's gap stops holding
//  findingsVariant: true    the hunt goal has a pending widening
//  findingsEmerging: true   an emerging finding is published
export type Knobs = {
  findingsEnabled?: boolean;
  findingsRun?:
    | "pending"
    | "incomplete"
    | "failed"
    | "paused"
    | "busy"
    | "skipped"
    | null;
  findingsShift?: boolean;
  findingsRefound?: boolean;
  findingsAgent?: false | "excluded";
  findingsRefuter?: "concede" | "refute" | "bluff";
  findingsSpent?: boolean;
  findingsGrantee?: "full" | "partial";
  findingsDraft?: "cannot" | "unfilled";
  findingsHunt?: "ran" | "unchanged" | "no_ai" | "budget";
  findingsLeadShift?: boolean;
  findingsLeadActed?: boolean;
  findingsVariant?: boolean;
  findingsEmerging?: boolean;
};
export const knobs = config as typeof config & Knobs;
const KNOBS: (keyof Knobs)[] = [
  "findingsEnabled",
  "findingsRun",
  "findingsShift",
  "findingsRefound",
  "findingsAgent",
  "findingsRefuter",
  "findingsSpent",
  "findingsGrantee",
  "findingsDraft",
  "findingsHunt",
  "findingsLeadShift",
  "findingsLeadActed",
  "findingsVariant",
  "findingsEmerging",
];

/** What a finding's run saw of it: the event the lifecycle takes (a Seen). */
export type Seen = {
  strength: "opens" | "keeps";
  magnitude: number;
  targets: Target[];
  successOn: string | null;
};
export type GoldenFinding = { finding: number; seen: Seen };
export type GoldenState = {
  run: FindingRun;
  lost: { fingerprint: string; reason: string }[];
  findings: GoldenFinding[];
};
export type Golden = {
  ids: { load: string; version: string };
  goals: Goal[];
  variants: Record<string, HuntVariant[]>;
  findings: Finding[];
  states: Record<string, GoldenState>;
};

let golden: Golden | undefined;
/** The generated golden, read once. */
export function goldenOf(): Golden {
  golden ??= JSON.parse(
    readFileSync(
      new URL(
        "../../backend/findings/testdata/mock/findings.json",
        import.meta.url,
      ),
      "utf8",
    ),
  ) as Golden;
  return golden;
}

/** The golden's state the knobs name, `<timeline>[+<facet>][+emerging]`. */
export function stateKey(agentOn = true): string {
  const timeline = knobs.findingsLeadActed
    ? "lead_acted"
    : knobs.findingsLeadShift
      ? "lead_shift"
      : knobs.findingsShift
        ? knobs.findingsRefound === false
          ? "shift_lost"
          : "shift"
        : "base";
  const facet =
    knobs.findingsAgent === false || !agentOn
      ? "+agent_off"
      : knobs.findingsAgent === "excluded"
        ? "+agent_excluded"
        : knobs.findingsSpent
          ? "+spent"
          : knobs.findingsRefuter === "refute"
            ? "+refuter_refute"
            : knobs.findingsRefuter === "bluff"
              ? "+refuter_bluff"
              : "";
  return timeline + facet + (knobs.findingsEmerging ? "+emerging" : "");
}

export type Item = {
  finding: Finding;
  seen: Seen;
  // The reads its proof rests on, by evidence id: what `admit` is asked about.
  reads: Map<string, object>;
  status: Status;
  decidedByUserId?: string;
  decidedAt?: string;
  staleAt?: string;
  firstSeenAt: string;
  lastSeenAt: string;
  lastCheckedAt: string;
};

export type OntologyFindings = {
  key?: string;
  loadId?: string;
  run?: FindingRun;
  items: Map<string, Item>;
  // When each finding was last re-checked, and every re-check of the ontology.
  checked: Map<string, number>;
  checks: number[];
  // The last time a run was asked of the ontology, and of each hunt.
  runAsked?: number;
  huntAsked: Map<string, number>;
};

const ontologies = new Map<string, OntologyFindings>();
export const settings = new Map<
  string,
  {
    enabled: boolean;
    agentEnabled: boolean;
    monthlyUsdMicros: number;
    mutedFamilies: FindingFamily[];
  }
>();
export const DEFAULT_CAP_MICROS = 10_000_000;

onReset(() => {
  for (const k of KNOBS) delete knobs[k];
  ontologies.clear();
  settings.clear();
});

/** The findings month's cap and what the mock says is spent of it. */
export const monthOf = (workspaceId: string) => {
  const cap = settingsOf(workspaceId).monthlyUsdMicros || DEFAULT_CAP_MICROS;
  return { cap, spent: knobs.findingsSpent ? cap : 412_000 };
};

export const settingsOf = (workspaceId: string) => {
  let s = settings.get(workspaceId);
  if (!s) {
    s = {
      enabled: true,
      agentEnabled: true,
      monthlyUsdMicros: 0,
      mutedFamilies: [],
    };
    settings.set(workspaceId, s);
  }
  return s;
};

export const ontologyState = (ontologyId: string) => {
  let o = ontologies.get(ontologyId);
  if (!o) {
    o = {
      items: new Map(),
      checked: new Map(),
      checks: [],
      huntAsked: new Map(),
    };
    ontologies.set(ontologyId, o);
  }
  return o;
};

/** The golden's finding with this load and version in place of its stand-ins. */
function localized<T>(f: T, loadId: string, versionId: string, run: string): T {
  const g = goldenOf().ids;
  return JSON.parse(
    JSON.stringify(f)
      .replaceAll(g.load, loadId)
      .replaceAll(`${g.load}-prev`, `${loadId}_prev`)
      .replaceAll(g.version, versionId)
      .replaceAll("run-golden-2", `${run}_2`)
      .replaceAll("run-golden", `${run}_1`),
  ) as T;
}

/** The reads a finding's proof holds, by evidence id. */
function readsOf(f: Finding): Map<string, object> {
  const proof = JSON.parse(f.proof?.json ?? "{}") as {
    evidence?: { id: string; read: object }[];
  };
  return new Map((proof.evidence ?? []).map((e) => [e.id, e.read]));
}

const KIND: Record<string, FindingKindName> = {
  FOUNDRY_FINDING_KIND_INSIGHT: "insight",
  FOUNDRY_FINDING_KIND_CHANGE: "change",
  FOUNDRY_FINDING_KIND_DECISION: "decision",
  FOUNDRY_FINDING_KIND_LEAD: "lead",
  FOUNDRY_FINDING_KIND_EMERGING: "emerging",
};
export const kindName = (f: Finding) => KIND[f.kind]!;

/**
 * A run of the ontology: the golden's state the knobs name, applied to what
 * is there. Findings it sees take the lifecycle's Seen, those it lost its
 * Lost (the golden names why), and any other open one goes stale as not
 * found again, unless it is a model's and the run skipped model work, whose
 * code re-check holds it.
 */
export function run(
  ontologyId: string,
  loadId: string,
  versionId: string,
  agentOn: boolean,
): OntologyFindings {
  const st = ontologyState(ontologyId);
  const key = stateKey(agentOn);
  const g = goldenOf();
  const state = g.states[key] ?? g.states["base"]!;
  const at = now();
  const runId = `run_${loadId}`;
  st.key = key;
  st.loadId = loadId;
  st.run = {
    ...localized(state.run, loadId, versionId, runId),
    startedAt: at,
    finishedAt: at,
  };
  const present = new Set<string>();
  for (const gf of state.findings) {
    const f = localized(g.findings[gf.finding]!, loadId, versionId, runId);
    present.add(f.fingerprint);
    const item = st.items.get(f.fingerprint);
    let moved: ReturnType<typeof next>;
    try {
      moved = next(kindName(f), item?.status ?? null, {
        e: "seen",
        ...gf.seen,
      });
    } catch (e) {
      if (e instanceof BadTransition) continue;
      throw e;
    }
    if (!moved.to) continue;
    const kept = moved.to.s === "new" ? {} : { ...item };
    st.items.set(f.fingerprint, {
      ...kept,
      finding: f,
      seen: gf.seen,
      reads: readsOf(f),
      status: moved.to,
      firstSeenAt: item?.firstSeenAt ?? at,
      lastSeenAt: at,
      lastCheckedAt: item?.lastCheckedAt ?? at,
    });
  }
  const lost = new Map(state.lost.map((l) => [l.fingerprint, l.reason]));
  const modelSkipped = key.includes("+agent_") || key.includes("+spent");
  for (const [fp, item] of st.items) {
    if (present.has(fp)) continue;
    const reason = lost.get(fp);
    if (
      !reason &&
      modelSkipped &&
      item.finding.origin === "FOUNDRY_FINDING_ORIGIN_AGENT"
    )
      continue;
    try {
      const moved = next(kindName(item.finding), item.status, {
        e: "lost",
        reason: reason ?? "not_refound",
      });
      if (moved.to && moved.to.s === "stale" && item.status.s !== "stale")
        item.staleAt = at;
      if (moved.to) item.status = moved.to;
    } catch (e) {
      if (!(e instanceof BadTransition)) throw e;
    }
  }
  return st;
}

/** The ontology's findings as its current load has them, run when a knob moved. */
export function current(
  ontologyId: string,
  loadId: string | undefined,
  versionId: string | undefined,
  agentOn: boolean,
): OntologyFindings | undefined {
  const st = ontologyState(ontologyId);
  if (!loadId || !versionId) {
    st.items.clear();
    st.key = st.loadId = st.run = undefined;
    return undefined;
  }
  return st.key === stateKey(agentOn) && st.loadId === loadId
    ? st
    : run(ontologyId, loadId, versionId, agentOn);
}

const OPEN = ["new", "acknowledged", "accepted"];
export const isOpen = (i: Item) => OPEN.includes(i.status.s);

const STATUS_ENUM: Record<string, string> = {
  new: "FOUNDRY_FINDING_STATUS_NEW",
  acknowledged: "FOUNDRY_FINDING_STATUS_ACKNOWLEDGED",
  accepted: "FOUNDRY_FINDING_STATUS_ACCEPTED",
  dismissed: "FOUNDRY_FINDING_STATUS_DISMISSED",
  stale: "FOUNDRY_FINDING_STATUS_STALE",
};
const REASON_ENUM: Record<DismissReasonName, string> = {
  not_a_fit: "FOUNDRY_DISMISS_REASON_NOT_A_FIT",
  already_handled: "FOUNDRY_DISMISS_REASON_ALREADY_HANDLED",
  wrong_match: "FOUNDRY_DISMISS_REASON_WRONG_MATCH",
};
export const DISMISS_REASONS: Record<string, DismissReasonName> =
  Object.fromEntries(
    Object.entries(REASON_ENUM).map(([k, v]) => [v, k as DismissReasonName]),
  );
// Stale reasons that carry what changed (findings' StaleDataChanged,
// StaleFlipped and StaleNotRechecked).
const DETAILED = ["data_changed", "flipped", "not_rechecked"];

/** The finding as the API sends it: its status as the lifecycle holds it. */
export function toFinding(
  item: Item,
  withProof: boolean,
  admitted: (read: object) => boolean = () => true,
): Finding {
  const f: Finding = JSON.parse(JSON.stringify(item.finding));
  const s = item.status;
  f.status = STATUS_ENUM[s.s] as Finding["status"];
  f.firstSeenAt = item.firstSeenAt;
  f.lastSeenAt = item.lastSeenAt;
  f.lastCheckedAt = item.lastCheckedAt;
  if (item.decidedByUserId) f.decidedByUserId = item.decidedByUserId;
  if (item.decidedAt) f.decidedAt = item.decidedAt;
  if (s.s === "accepted")
    f.accepted = {
      optionId: s.option,
      proofHash: s.proofHash,
      byUserId: item.decidedByUserId ?? "",
      at: item.decidedAt ?? item.lastSeenAt,
    };
  if (s.s === "dismissed" && s.lead)
    f.dismissReason = REASON_ENUM[s.lead.reason] as Finding["dismissReason"];
  if (s.s === "stale")
    f.stale = {
      reason:
        `FOUNDRY_FINDING_STALE_REASON_${s.reason.toUpperCase()}` as FindingStaleReason,
      ...(DETAILED.includes(s.reason)
        ? {
            detail: {
              since: item.lastSeenAt.slice(0, 10),
              claim: "c1",
              before: "1",
              after: "2",
              flip: "f",
            },
          }
        : {}),
      was: STATUS_ENUM[s.was.s] as Finding["status"],
      at: item.staleAt ?? item.lastSeenAt,
    };
  // A verified flip whose impact read isn't whole for the viewer is left out,
  // with its evidence.
  const hidden = hiddenImpacts(item, admitted);
  if (hidden.size && f.decision)
    f.decision.flips = f.decision.flips.filter(
      (x) => !("verified" in x) || !hidden.has(x.verified.impact),
    );
  // A dismissed finding keeps no proof; the list never carries one.
  if (!withProof || s.s === "dismissed") delete f.proof;
  else if (hidden.size && f.proof) {
    const proof = JSON.parse(f.proof.json) as { evidence: { id: string }[] };
    proof.evidence = proof.evidence.filter((e) => !hidden.has(e.id));
    f.proof = { ...f.proof, json: JSON.stringify(proof) };
  }
  return f;
}

/** The status a dismissal needs of an open finding's `was`. */
export const wasOf = (s: Status): OpenStatus | undefined =>
  s.s === "stale" ? s.was : undefined;

/** Applies an event a person caused; BadTransition when the status doesn't take it. */
export function decide(item: Item, event: Event, userId: string) {
  const moved = next(kindName(item.finding), item.status, event);
  if (!moved.to) throw new BadTransition("no such transition");
  item.status = moved.to;
  if (event.e === "restore") {
    delete item.decidedByUserId;
    delete item.decidedAt;
  } else {
    item.decidedByUserId = userId;
    item.decidedAt = now();
  }
  if (moved.to.s === "stale") item.staleAt = now();
}

export const ORDER = ["new", "acknowledged", "accepted", "stale", "dismissed"];

/** Items in the store's order: status, score descending, fingerprint. */
export function ordered(items: Iterable<Item>): Item[] {
  return [...items].sort(
    (a, b) =>
      ORDER.indexOf(a.status.s) - ORDER.indexOf(b.status.s) ||
      b.finding.score.score - a.finding.score.score ||
      a.finding.fingerprint.localeCompare(b.finding.fingerprint),
  );
}

/** A goal archived: its open findings go stale, a hunt's dismissed leads are deleted. */
export function archiveGoalFindings(ontologyId: string, goalId: string) {
  const st = ontologyState(ontologyId);
  const at = now();
  for (const [fp, item] of st.items) {
    if (item.finding.goalId !== goalId) continue;
    if (item.status.s === "dismissed") {
      if (kindName(item.finding) === "lead") st.items.delete(fp);
      continue;
    }
    const moved = next(kindName(item.finding), item.status, {
      e: "lost",
      reason: "goal_archived",
    });
    if (moved.to?.s === "stale" && item.status.s !== "stale") item.staleAt = at;
    if (moved.to) item.status = moved.to;
  }
}

/** The evidence ids of a decision's verified flips whose impact read isn't whole for the viewer. */
export function hiddenImpacts(
  item: Item,
  admitted: (read: object) => boolean,
): Set<string> {
  const out = new Set<string>();
  for (const flip of item.finding.decision?.flips ?? [])
    if ("verified" in flip) {
      const read = item.reads.get(flip.verified.impact);
      if (read && !admitted(read)) out.add(flip.verified.impact);
    }
  return out;
}
