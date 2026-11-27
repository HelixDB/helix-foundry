import { fail, now, type MockReply, type MockRoute } from "../http";
import { wired } from "../findings/wire";
import {
  BadTransition,
  type DismissReasonName,
  type Event,
} from "../findings/lifecycle";
import {
  monthOf,
  DISMISS_REASONS,
  current,
  decide,
  isOpen,
  knobs,
  kindName,
  ontologyState,
  ordered,
  run,
  settingsOf,
  toFinding,
  type Item,
} from "../findings/store";
import type {
  FindingFamily,
  FindingRun,
  FindingsCount,
  FindingsSettings,
  FindingsSummary,
  Segment,
} from "../findings/types";
import {
  admitterOf,
  findingsOn,
  isReplied,
  managerOnly,
  scopeOf,
  viewerOf,
  visible,
  whole,
  type Scope,
  type Viewer,
} from "../findings/viewer";
import { isReply, membership } from "../state";
import { foundryPrecondition } from "./ai";
import { huntNow } from "./goals";
import { currentLoadId, currentLoadVersionId } from "./loads";
import { workspaceOntologies } from "./ontologies";
import { queryReads } from "./workspaces";

// The findings routes (api/findings.go): a list of what the ontology's latest
// run published, one finding with its proof, a person's re-check and
// decisions, Hunt now, the open counts the sidebar polls and the findings
// settings. The state is in memory and applies the golden per knob
// (../findings/store.ts, which names the knobs); a grantee is shown only the
// findings whose reads are whole for its grants, and the counts of the
// whole load only when it holds it.

const BASE = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";
const W = "/v1/workspaces/{workspaceId}/foundry";
const PAGE = 20,
  MAX_PAGE = 50;
const CHECK_EVERY_MS = 5 * 60_000,
  CHECKS_PER_HOUR = 12,
  RUN_EVERY_MS = 60 * 60_000;

const FAMILIES = new Set<string>([
  "FOUNDRY_FINDING_FAMILY_VOLUME",
  "FOUNDRY_FINDING_FAMILY_BREAKS",
  "FOUNDRY_FINDING_FAMILY_MIX",
  "FOUNDRY_FINDING_FAMILY_TREND",
  "FOUNDRY_FINDING_FAMILY_FRESHNESS",
  "FOUNDRY_FINDING_FAMILY_COVERAGE",
  "FOUNDRY_FINDING_FAMILY_FLAGS",
  "FOUNDRY_FINDING_FAMILY_CONCENTRATION",
  "FOUNDRY_FINDING_FAMILY_OUTLIER",
  "FOUNDRY_FINDING_FAMILY_CYCLE_TIME",
  "FOUNDRY_FINDING_FAMILY_SEGMENT_TREND",
  "FOUNDRY_FINDING_FAMILY_HUB",
  "FOUNDRY_FINDING_FAMILY_SOURCE_GAP",
  "FOUNDRY_FINDING_FAMILY_GOAL_PROGRESS",
  "FOUNDRY_FINDING_FAMILY_LONG_TREND",
  "FOUNDRY_FINDING_FAMILY_COHORT",
  "FOUNDRY_FINDING_FAMILY_HUNT",
]);
const KINDS = new Set(
  ["INSIGHT", "CHANGE", "DECISION", "LEAD", "EMERGING"].map(
    (k) => `FOUNDRY_FINDING_KIND_${k}`,
  ),
);
const TABS = new Set(
  ["DECISIONS", "HEALTH", "LEADS"].map((k) => `FOUNDRY_FINDING_TAB_${k}`),
);
const STATUSES = new Set(
  ["NEW", "ACKNOWLEDGED", "ACCEPTED", "DISMISSED", "STALE"].map(
    (k) => `FOUNDRY_FINDING_STATUS_${k}`,
  ),
);

/** The latest run as a viewer sees it, with the knob's state of it. */
function runOf(st: { run?: FindingRun }, v: Viewer): FindingRun | undefined {
  if (!st.run || knobs.findingsRun === "pending") return undefined;
  const r: FindingRun = { ...st.run };
  switch (knobs.findingsRun) {
    case "skipped":
      r.skipped = ["too_broad"];
      r.coverageJson = JSON.stringify({ skipped: { too_broad: 2 } });
      break;
    case "incomplete":
      r.status = "FOUNDRY_FINDING_RUN_STATUS_INCOMPLETE";
      break;
    case "failed":
      r.status = "FOUNDRY_FINDING_RUN_STATUS_FAILED";
      break;
    case "paused":
      r.status = "FOUNDRY_FINDING_RUN_STATUS_PAUSED";
      r.agent = "FOUNDRY_FINDING_AGENT_STATE_PAUSED";
      r.agentReason = "The database's queries are paused.";
      break;
    case "busy":
      r.status = "FOUNDRY_FINDING_RUN_STATUS_RUNNING";
      delete r.finishedAt;
      break;
  }
  // The whole load's numbers go to those who hold the whole load.
  if (!whole(v)) {
    delete r.countsJson;
    delete r.coverageJson;
    delete r.helixRequests;
    delete r.usdMicros;
  }
  return r;
}

/** The items a viewer may see: findings of a run that published, not of a muted family. */
function shown(s: Scope): Item[] {
  if (
    !s.st ||
    knobs.findingsRun === "pending" ||
    knobs.findingsRun === "skipped"
  )
    return [];
  const muted = settingsOf(s.o.workspaceId).mutedFamilies;
  return [...s.st.items.values()].filter((i) =>
    visible(s.v, i, muted, s.admitted),
  );
}

const retryIn = (ms: number) => {
  const s = Math.max(1, Math.round(ms / 1000));
  const h = Math.floor(s / 3600),
    m = Math.floor((s % 3600) / 60);
  return `${h ? `${h}h` : ""}${h || m ? `${m}m` : ""}${s % 60}s`;
};

const transition = (ws: string, e: unknown): MockReply =>
  foundryPrecondition(
    ws,
    "FOUNDRY_FINDING_TRANSITION",
    e instanceof BadTransition ? e.message : "no such transition",
  );

/** A decision route: the owner's or admin's event on one finding. */
function decideRoute(
  suffix: string,
  event: (item: Item, body: Record<string, unknown>) => Event | MockReply,
): MockRoute {
  return {
    method: "POST",
    path: `${BASE}/findings/{fingerprint}:${suffix}`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const denied = managerOnly(s);
      if (denied) return denied;
      const item = s.st?.items.get(req.params.fingerprint!);
      if (!item) return fail("NOT_FOUND", "finding not found");
      const ev = event(item, (req.body || {}) as Record<string, unknown>);
      if ("status" in ev) return ev;
      try {
        decide(item, ev, s.v.userId);
      } catch (e) {
        return transition(s.o.workspaceId, e);
      }
      // A restored lead is deleted for its pass to find again.
      if (ev.e === "restore" && kindName(item.finding) === "lead") {
        s.st!.items.delete(item.finding.fingerprint);
        return wired("v1FoundryFindingResponse", {});
      }
      return wired("v1FoundryFindingResponse", {
        finding: toFinding(item, false),
      });
    },
  };
}

export const findingsRoutes: MockRoute[] = [
  {
    method: "GET",
    path: `${BASE}/findings`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const q = req.query;
      const size = Number(q.get("pageSize") || 0);
      if (size < 0 || !Number.isInteger(size))
        return fail("INVALID_ARGUMENT", "page_size is not negative");
      const statuses = q.getAll("status");
      for (const st of statuses)
        if (!STATUSES.has(st))
          return fail("INVALID_ARGUMENT", "status names a status");
      const kind = q.get("kind"),
        tab = q.get("tab");
      if (
        (kind &&
          !KINDS.has(kind) &&
          kind !== "FOUNDRY_FINDING_KIND_UNSPECIFIED") ||
        (tab && !TABS.has(tab) && tab !== "FOUNDRY_FINDING_TAB_UNSPECIFIED")
      )
        return fail("INVALID_ARGUMENT", "kind and tab name a kind and a tab");
      const subject = q.get("subject");
      const at = subject?.indexOf(":") ?? -1;
      if (subject && (at < 1 || at === subject.length - 1))
        return fail("INVALID_ARGUMENT", "subject is type:id");
      let from = 0;
      const token = q.get("pageToken");
      if (token) {
        try {
          from = JSON.parse(Buffer.from(token, "base64url").toString()).from;
          if (!Number.isInteger(from) || from < 0) throw new Error();
        } catch {
          return fail(
            "INVALID_ARGUMENT",
            "page_token is not one this list returned",
          );
        }
      }
      const goalId = q.get("goalId");
      const all = ordered(shown(s)).filter((i) => {
        const f = i.finding;
        return (
          (!statuses.length ||
            statuses.includes(toFinding(i, false, s.admitted).status)) &&
          (!kind ||
            kind === "FOUNDRY_FINDING_KIND_UNSPECIFIED" ||
            f.kind === kind) &&
          (!tab ||
            tab === "FOUNDRY_FINDING_TAB_UNSPECIFIED" ||
            f.tab === tab) &&
          (!goalId || f.goalId === goalId) &&
          (!subject ||
            (f.lead &&
              `${f.lead.subject.type}:${f.lead.subject.id}` === subject))
        );
      });
      const n = Math.min(size || PAGE, MAX_PAGE);
      const page = all.slice(from, from + n);
      const nextFrom = from + n;
      return wired("v1ListFoundryFindingsResponse", {
        findings: page.map((i) => toFinding(i, false, s.admitted)),
        nextPageToken:
          nextFrom < all.length
            ? Buffer.from(JSON.stringify({ from: nextFrom })).toString(
                "base64url",
              )
            : "",
        ...(s.st && runOf(s.st, s.v) ? { latestRun: runOf(s.st, s.v) } : {}),
        enabled: s.enabled,
      });
    },
  },
  {
    method: "GET",
    path: `${BASE}/findings/{fingerprint}`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const item = shown(s).find(
        (i) => i.finding.fingerprint === req.params.fingerprint,
      );
      if (!item) return fail("NOT_FOUND", "finding not found");
      return wired("v1FoundryFindingResponse", {
        finding: toFinding(item, true, s.admitted),
      });
    },
  },
  decideRoute("acknowledge", () => ({ e: "acknowledge" })),
  decideRoute("accept", (item, body) => {
    const f = item.finding;
    if (f.kind !== "FOUNDRY_FINDING_KIND_DECISION")
      return foundryPrecondition(
        "",
        "FOUNDRY_FINDING_TRANSITION",
        `only a decision is accepted: acknowledge or dismiss this ${kindName(f)}`,
      );
    const option = String(body.optionId || "");
    if (!option) return fail("INVALID_ARGUMENT", "option_id is required");
    if (!f.decision!.options.some((o) => o.id === option))
      return fail(
        "INVALID_ARGUMENT",
        `"${option}" is not one of the decision's options`,
      );
    return {
      e: "accept",
      option,
      proofHash: f.proof?.hash ?? item.finding.proof?.hash ?? "",
    };
  }),
  decideRoute("dismiss", (item, body) => {
    if (kindName(item.finding) === "lead") {
      const reason = DISMISS_REASONS[String(body.reason || "")];
      if (!reason)
        return fail(
          "INVALID_ARGUMENT",
          "a lead is dismissed with a reason: not_a_fit, already_handled or wrong_match",
        );
      return {
        e: "dismiss",
        reason: reason as DismissReasonName,
        successOn: item.seen.successOn,
      };
    }
    return {
      e: "dismiss",
      magnitude: item.seen.magnitude,
      targets: item.seen.targets,
    };
  }),
  decideRoute("restore", () => ({ e: "restore" })),
  {
    method: "POST",
    path: `${BASE}/findings:discover`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const denied = managerOnly(s);
      if (denied) return denied;
      if (!s.enabled)
        return foundryPrecondition(
          s.o.workspaceId,
          "FOUNDRY_FINDINGS_OFF",
          "findings are switched off for this workspace",
        );
      if (!s.loadId || !s.versionId)
        return fail(
          "FAILED_PRECONDITION",
          "load the ontology before it is measured",
        );
      const goalId = String(req.body?.goalId || "");
      const ont = ontologyState(s.o.id);
      const at = Date.now();
      if (goalId) {
        const asked = huntNow(s.o.id, goalId, at);
        if (typeof asked !== "number") return asked;
      } else {
        if (ont.runAsked && at - ont.runAsked < RUN_EVERY_MS)
          return fail(
            "RESOURCE_EXHAUSTED",
            `too many run requests: try again in ${retryIn(RUN_EVERY_MS - (at - ont.runAsked))}`,
          );
        ont.runAsked = at;
      }
      // The run happens at once; its due time is the worker's pace.
      run(
        s.o.id,
        s.loadId,
        s.versionId,
        settingsOf(s.o.workspaceId).agentEnabled,
      );
      return wired("v1DiscoverFoundryFindingsResponse", {
        dueAt: new Date(at + 30_000).toISOString(),
      });
    },
  },
  {
    method: "POST",
    path: `${BASE}/findings/{fingerprint}:check`,
    handle: (req) => {
      const s = scopeOf(req);
      if (isReplied(s)) return s;
      const item = shown(s).find(
        (i) => i.finding.fingerprint === req.params.fingerprint,
      );
      if (!item) return fail("NOT_FOUND", "finding not found");
      const ws = s.o.workspaceId;
      if (item.status.s === "dismissed")
        return foundryPrecondition(
          ws,
          "FOUNDRY_FINDING_NO_PROOF",
          "a dismissed finding keeps no proof: restore it first",
        );
      const st = s.st!;
      const at = Date.now();
      st.checks = st.checks.filter((t) => at - t < 60 * 60_000);
      const last = st.checked.get(item.finding.fingerprint);
      if (last && at - last < CHECK_EVERY_MS)
        return fail(
          "RESOURCE_EXHAUSTED",
          `too many check requests: try again in ${retryIn(CHECK_EVERY_MS - (at - last))}`,
        );
      if (st.checks.length >= CHECKS_PER_HOUR)
        return fail(
          "RESOURCE_EXHAUSTED",
          `too many check requests: try again in ${retryIn(60 * 60_000 - (at - st.checks[0]!))}`,
        );
      st.checked.set(item.finding.fingerprint, at);
      st.checks.push(at);
      item.lastCheckedAt = now();
      // A finding the run ended no longer holds; the next run settles it.
      const holds = item.status.s !== "stale";
      return wired("v1CheckFoundryFindingResponse", {
        finding: toFinding(item, false, s.admitted),
        holds,
        changes: holds ? [] : lostWords(item),
      });
    },
  },
  {
    method: "GET",
    path: `${W}/findings-summary`,
    handle: (req) => {
      const m = membership(req.params.workspaceId!, req.principal.user.id);
      if (isReply(m)) return m;
      // A member who can't query a database sees nothing of its ontology.
      const none = !req.grantee && !queryReads(m);
      const ontologies: FindingsSummary[] = [];
      for (const o of workspaceOntologies(m.workspaceId)) {
        const held = req.grantee?.covered.get(o.id);
        if (none || (req.grantee && !held)) continue;
        const loadId = held?.loadId ?? currentLoadId(o.id),
          versionId = held?.versionId ?? currentLoadVersionId(o.id);
        if (!loadId || !versionId) continue;
        const set = settingsOf(m.workspaceId);
        const st = findingsOn(m.workspaceId)
          ? current(o.id, loadId, versionId, set.agentEnabled)
          : undefined;
        const v = viewerOf(req, m, o.id);
        const admitted = admitterOf(req, v, o.id, versionId);
        const counts = new Map<string, FindingsCount>();
        if (
          st &&
          knobs.findingsRun !== "pending" &&
          knobs.findingsRun !== "skipped"
        )
          for (const i of st.items.values()) {
            if (!isOpen(i) || !visible(v, i, set.mutedFamilies, admitted))
              continue;
            const k = `${i.finding.kind}|${i.finding.tab}`;
            const c = counts.get(k) ?? {
              kind: i.finding.kind,
              tab: i.finding.tab,
              open: "0",
              new: "0",
            };
            c.open = String(Number(c.open) + 1);
            if (i.status.s === "new") c.new = String(Number(c.new) + 1);
            counts.set(k, c);
          }
        ontologies.push({
          ontologyId: o.id,
          ...(counts.size
            ? {
                counts: [...counts.entries()]
                  .sort(([a], [b]) => a.localeCompare(b))
                  .map(([, c]) => c),
              }
            : {}),
          ...(knobs.findingsRun === "busy" ? { running: true } : {}),
        });
      }
      return wired("v1GetFoundryFindingsSummaryResponse", { ontologies });
    },
  },
  {
    method: "GET",
    path: `${W}/findings-settings`,
    handle: (req) => {
      const m = membership(req.params.workspaceId!, req.principal.user.id);
      if (isReply(m)) return m;
      return wired("v1FoundryFindingsSettingsResponse", {
        settings: settingsBody(m.workspaceId),
      });
    },
  },
  {
    method: "PATCH",
    path: `${W}/findings-settings`,
    handle: (req) => {
      const m = membership(req.params.workspaceId!, req.principal.user.id);
      if (isReply(m)) return m;
      if (m.role !== "WORKSPACE_ROLE_OWNER")
        return fail(
          "PERMISSION_DENIED",
          "only the workspace's owner changes its findings settings",
        );
      const b = (req.body || {}) as Record<string, unknown>;
      const set = settingsOf(m.workspaceId);
      if (b.monthlyUsdMicros !== undefined) {
        const micros = Number(b.monthlyUsdMicros);
        if (!Number.isInteger(micros) || micros < 0)
          return fail("INVALID_ARGUMENT", "monthly_usd_micros is not negative");
        set.monthlyUsdMicros = micros;
      }
      if (b.setMutedFamilies === true) {
        const families = (b.mutedFamilies ?? []) as string[];
        if (families.some((f) => !FAMILIES.has(f)))
          return fail("INVALID_ARGUMENT", "muted_families names a family");
        set.mutedFamilies = families as FindingFamily[];
      }
      if (typeof b.enabled === "boolean") set.enabled = b.enabled;
      if (typeof b.agentEnabled === "boolean")
        set.agentEnabled = b.agentEnabled;
      return wired("v1FoundryFindingsSettingsResponse", {
        settings: settingsBody(m.workspaceId),
      });
    },
  },
];

function settingsBody(workspaceId: string): FindingsSettings {
  const set = settingsOf(workspaceId);
  const { cap, spent } = monthOf(workspaceId);
  const unavailable =
    knobs.findingsAgent === false
      ? "No AI provider is set up for this workspace."
      : knobs.findingsAgent === "excluded"
        ? "The workspace's model server takes fewer than three calls at once."
        : "";
  return {
    enabled: set.enabled,
    agentEnabled: set.agentEnabled,
    monthlyUsdMicros: String(set.monthlyUsdMicros),
    mutedFamilies: set.mutedFamilies,
    effectiveMonthlyUsdMicros: String(cap),
    spentUsdMicros: String(spent),
    agentAvailable: !unavailable,
    ...(unavailable ? { agentUnavailableReason: unavailable } : {}),
  };
}

/** What a re-check says of a finding the run ended (findings.go lostWords). */
function lostWords(item: Item): Segment[] {
  const s = item.status;
  if (s.s !== "stale") return [];
  const text = (t: string): Segment[] => [{ text: t }];
  switch (s.reason) {
    case "time_passed":
      return text("It held when it was measured; the day has passed.");
    case "schema_gone":
      return text(
        "It reads a type, property or link the ontology no longer has.",
      );
    case "goal_changed":
      return text("Its goal's criteria changed and it no longer fits them.");
    case "subject_gone":
      return text("The entity is no longer in the load.");
    case "acted":
      return text("It has been acted on: the gap no longer holds.");
    case "data_changed":
      return text("Claim c1 no longer holds: it was 1, now 2.");
    case "flipped":
      return text("What would flip it has happened: f.");
    default:
      return text("It no longer holds.");
  }
}
