import type {
  AcceptFindingRequest,
  ConfirmHuntVariantRequest,
  CreateGoalRequest,
  DismissFindingRequest,
  DiscoverFindingsRequest,
  DraftHuntRequest,
  DryRunHuntRequest,
  UpdateFindingsSettingsRequest,
  UpdateGoalRequest,
} from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { api } from "../../api";
import {
  dismissParam,
  failureText,
  familyParam,
  kindParam,
  parseCheckResponse,
  parseDraft,
  parseDryRun,
  parseFindingResponse,
  parseFindingsPage,
  parseGoalResponse,
  parseGoals,
  parseRestoreResponse,
  parseSettings,
  parseSummary,
  tabParam,
  type Check,
  type DismissReason,
  type Draft,
  type DryRun,
  type Family,
  type Finding,
  type FindingKind,
  type FindingTab,
  type FindingsPage,
  type Goal,
  type ParseFailure,
  type Parsed,
  type Settings,
  type StatusKind,
  type Summary,
} from "./model";

// The Decisions area's WFE calls, as TanStack Query options keyed by
// workspace, then ontology ([ws, "ontology", ontologyId, "findings" | "goals",
// ...], so what an ontology's jobs refresh refreshes these too) and the
// actions that change a finding, a goal or a switch. Every route is on the
// /papi allowlist's Decisions section. An answer is read without trust
// (./model.ts): one that doesn't parse throws a FindingsParseError.

const enc = encodeURIComponent;
const ws_ = (ws: string) => `/v1/workspaces/${enc(ws)}/foundry`;
const at = (ws: string, o: string) => `${ws_(ws)}/ontologies/${enc(o)}`;
const one = (ws: string, o: string, fingerprint: string) =>
  `${at(ws, o)}/findings/${enc(fingerprint)}`;

/** An answer the site couldn't read (a contract it doesn't know). */
export class FindingsParseError extends Error {
  constructor(readonly failure: ParseFailure) {
    super(failureText(failure));
  }
}
const read = <T>(p: Parsed<T>): T => {
  if (!p.ok) throw new FindingsParseError(p.failure);
  return p.value;
};

/** The pages a list follows at most (50 each): an ontology holds at most 500 open findings. */
const MAX_PAGES = 12;

/** What a findings list asks for; every part left out selects all. */
export type FindingsFilter = {
  tab?: FindingTab;
  kind?: FindingKind;
  // Several statuses are one read ("Kept" is acknowledged and accepted).
  status?: readonly StatusKind[];
  // A hunt goal's leads only.
  goalId?: string;
  // One lead by its subject.
  subject?: { type: string; id: string };
};

const statusParam = (s: StatusKind) =>
  `FOUNDRY_FINDING_STATUS_${s.toUpperCase()}`;
const filterKey = (f: FindingsFilter) =>
  [
    f.tab ?? "",
    f.kind ?? "",
    (f.status ?? []).join(","),
    f.goalId ?? "",
    f.subject ? `${f.subject.type}:${f.subject.id}` : "",
  ].join("|");

/** The query string of one page of a list. */
export function listQuery(f: FindingsFilter, pageToken = ""): string {
  const q = new URLSearchParams();
  for (const s of f.status ?? []) q.append("status", statusParam(s));
  if (f.kind) q.set("kind", kindParam(f.kind));
  if (f.tab) q.set("tab", tabParam(f.tab));
  if (f.goalId) q.set("goalId", f.goalId);
  if (f.subject) q.set("subject", `${f.subject.type}:${f.subject.id}`);
  q.set("pageSize", "50");
  if (pageToken) q.set("pageToken", pageToken);
  return q.toString();
}

/** One page of a list, read without trust. */
export const findingsPage = async (
  ws: string,
  o: string,
  filter: FindingsFilter,
  token = "",
): Promise<FindingsPage> =>
  read(
    parseFindingsPage(
      await api<unknown>(`${at(ws, o)}/findings?${listQuery(filter, token)}`),
    ),
  );

export const findingsKey = (ws: string, o: string) =>
  [ws, "ontology", o, "findings"] as const;

export const findingQueries = {
  // The ontology's findings, every page (a partial grantee's pages can be
  // short or empty and still have a next one). The latest run and the
  // switches are the last page's, which every page repeats.
  list: (ws: string, o: string, filter: FindingsFilter = {}) => ({
    queryKey: [...findingsKey(ws, o), "list", filterKey(filter)],
    staleTime: 30_000,
    queryFn: async (): Promise<FindingsPage> => {
      const seen = new Set<string>();
      let page: FindingsPage | undefined,
        token = "";
      const findings: Finding[] = [];
      for (let i = 0; i < MAX_PAGES; i++) {
        page = await findingsPage(ws, o, filter, token);
        findings.push(...page.findings);
        token = page.nextPageToken;
        // A token is a position, so one never comes back.
        if (!token || seen.has(token)) break;
        seen.add(token);
      }
      return { ...page!, findings, nextPageToken: token };
    },
  }),
  // One finding with its proof.
  get: (ws: string, o: string, fingerprint: string) => ({
    queryKey: [...findingsKey(ws, o), "get", fingerprint],
    staleTime: 30_000,
    queryFn: async () =>
      read(parseFindingResponse(await api<unknown>(one(ws, o, fingerprint)))),
  }),
  // Open findings per ontology the caller may see, for the sidebar's badge
  // and the overview's notice: read every minute, every 15 s while a run is
  // live.
  summary: (ws: string) => ({
    queryKey: [ws, "findings-summary"],
    staleTime: 30_000,
    refetchInterval: (q: { state: { data?: Summary[] } }) =>
      q.state.data?.some((s) => s.running) ? 15_000 : 60_000,
    queryFn: async () =>
      read(parseSummary(await api<unknown>(`${ws_(ws)}/findings-summary`))),
  }),
  settings: (ws: string) => ({
    queryKey: [ws, "findings-settings"],
    staleTime: 30_000,
    queryFn: async () =>
      read(parseSettings(await api<unknown>(`${ws_(ws)}/findings-settings`))),
  }),
};

/** What events say of a finding: its kind and family, and the status it had when the person acted. */
const props = (f: Finding) => ({
  kind: f.kind,
  family: f.base.family,
  status: f.base.status.kind,
});

/** Re-reads what the finding's proof says now: stored against now (`finding` is the one after). */
export async function checkFinding(
  ws: string,
  o: string,
  f: Finding,
): Promise<Check> {
  const r = read(
    parseCheckResponse(
      await api<unknown>(`${one(ws, o, f.base.fingerprint)}:check`, {}),
    ),
  );
  trackEvent("finding_rechecked", { ...props(f), holds: r.holds });
  return r;
}
export async function acknowledgeFinding(ws: string, o: string, f: Finding) {
  const r = read(
    parseFindingResponse(
      await api<unknown>(`${one(ws, o, f.base.fingerprint)}:acknowledge`, {}),
    ),
  );
  trackEvent("finding_acknowledged", props(f));
  return r;
}
export async function acceptFinding(
  ws: string,
  o: string,
  f: Finding,
  optionId: string,
) {
  const body: AcceptFindingRequest = { optionId };
  const r = read(
    parseFindingResponse(
      await api<unknown>(`${one(ws, o, f.base.fingerprint)}:accept`, body),
    ),
  );
  trackEvent("finding_accepted", props(f));
  return r;
}
/** Dismisses; a lead needs its `reason`, the others take none. */
export async function dismissFinding(
  ws: string,
  o: string,
  f: Finding,
  reason?: DismissReason,
) {
  if (f.kind === "lead" && !reason)
    throw new Error("A lead is dismissed with a reason.");
  const body: DismissFindingRequest =
    f.kind === "lead" && reason ? { reason: dismissParam(reason) } : {};
  const r = read(
    parseFindingResponse(
      await api<unknown>(`${one(ws, o, f.base.fingerprint)}:dismiss`, body),
    ),
  );
  trackEvent("finding_dismissed", props(f));
  if (f.kind === "lead" && reason) trackEvent("lead_dismissed", { reason });
  return r;
}
/** Restores; a lead's is deleted for its pass to find it again, so none comes back. */
export async function restoreFinding(ws: string, o: string, f: Finding) {
  const r = read(
    parseRestoreResponse(
      await api<unknown>(`${one(ws, o, f.base.fingerprint)}:restore`, {}),
    ),
  );
  trackEvent("finding_restored", props(f));
  return r;
}
/** Asks a run of the ontology (once an hour), or with `goalId` hunts that goal now (once a day). */
export async function discoverFindings(
  ws: string,
  o: string,
  goalId?: string,
): Promise<string | undefined> {
  const body: DiscoverFindingsRequest = goalId ? { goalId } : {};
  const r = await api<{ dueAt?: string }>(
    `${at(ws, o)}/findings:discover`,
    body,
  );
  if (goalId) trackEvent("hunt_requested");
  return r.dueAt;
}

export const goalQueries = {
  list: (ws: string, o: string, archived = false) => ({
    queryKey: [ws, "ontology", o, "goals", archived ? "archived" : "active"],
    staleTime: 30_000,
    queryFn: async (): Promise<Goal[]> =>
      read(
        parseGoals(
          await api<unknown>(
            `${at(ws, o)}/goals${archived ? "?archived=true" : ""}`,
          ),
        ),
      ),
  }),
};
/** Goals and findings both move with a goal, so a change reads both again. */
export const goalsKey = (ws: string, o: string) =>
  [ws, "ontology", o, "goals"] as const;

const goalKind = (b: CreateGoalRequest): "unmeasured" | "metric" | "hunt" =>
  b.metric ? "metric" : b.hunt ? "hunt" : "unmeasured";
export async function createGoal(
  ws: string,
  o: string,
  body: CreateGoalRequest,
) {
  const r = read(
    parseGoalResponse(await api<unknown>(`${at(ws, o)}/goals`, body)),
  );
  trackEvent("goal_created", { kind: goalKind(body) });
  return r;
}
export async function updateGoal(
  ws: string,
  o: string,
  goalId: string,
  body: UpdateGoalRequest,
) {
  return read(
    parseGoalResponse(
      await api<unknown>(`${at(ws, o)}/goals/${enc(goalId)}`, body, "PATCH"),
    ),
  );
}
export async function archiveGoal(ws: string, o: string, goalId: string) {
  return read(
    parseGoalResponse(
      await api<unknown>(`${at(ws, o)}/goals/${enc(goalId)}:archive`, {}),
    ),
  );
}
/** Has the model draft criteria for a hunt from plain words (owners and admins, AI builds). */
export async function draftHunt(
  ws: string,
  o: string,
  text: string,
): Promise<Draft> {
  const body: DraftHuntRequest = { text };
  const d = read(
    parseDraft(await api<unknown>(`${at(ws, o)}/goals:draft-hunt`, body)),
  );
  trackEvent("hunt_drafted", {
    outcome: d.kind === "draft" ? "draft" : d.why,
  });
  return d;
}
/** Counts each criterion over the load, with named samples (the builder's live count). */
export async function dryRunHunt(
  ws: string,
  o: string,
  criteriaJson: string,
): Promise<DryRun> {
  const body: DryRunHuntRequest = { criteriaJson };
  return read(
    parseDryRun(await api<unknown>(`${at(ws, o)}/goals:dry-run`, body)),
  );
}
const variantAt = (ws: string, o: string, goalId: string, variant: string) =>
  `${at(ws, o)}/goals/${enc(goalId)}/variants/${enc(variant)}`;
/** Confirms a suggested variant; refused (ABORTED) when the criteria moved since `rev`. */
export async function confirmVariant(
  ws: string,
  o: string,
  goalId: string,
  variant: string,
  rev: number,
) {
  const body: ConfirmHuntVariantRequest = { rev };
  return read(
    parseGoalResponse(
      await api<unknown>(`${variantAt(ws, o, goalId, variant)}:confirm`, body),
    ),
  );
}
export async function dismissVariant(
  ws: string,
  o: string,
  goalId: string,
  variant: string,
) {
  return read(
    parseGoalResponse(
      await api<unknown>(`${variantAt(ws, o, goalId, variant)}:dismiss`, {}),
    ),
  );
}

/** What a PATCH of the switches changes; a field left out stays. */
export type SettingsChange = {
  enabled?: boolean;
  agentEnabled?: boolean;
  monthlyUsdMicros?: number;
  mutedFamilies?: readonly Family[];
};
export async function updateSettings(
  ws: string,
  change: SettingsChange,
): Promise<Settings> {
  const body: UpdateFindingsSettingsRequest = {
    ...(change.enabled !== undefined ? { enabled: change.enabled } : {}),
    ...(change.agentEnabled !== undefined
      ? { agentEnabled: change.agentEnabled }
      : {}),
    ...(change.monthlyUsdMicros !== undefined
      ? { monthlyUsdMicros: String(change.monthlyUsdMicros) }
      : {}),
    ...(change.mutedFamilies
      ? {
          mutedFamilies: change.mutedFamilies.map(familyParam),
          setMutedFamilies: true,
        }
      : {}),
  };
  const r = read(
    parseSettings(
      await api<unknown>(`${ws_(ws)}/findings-settings`, body, "PATCH"),
    ),
  );
  for (const field of [
    ["enabled", "enabled"],
    ["agentEnabled", "agent"],
    ["monthlyUsdMicros", "cap"],
    ["mutedFamilies", "muted_families"],
  ] as const)
    if (change[field[0]] !== undefined)
      trackEvent("findings_settings_changed", { field: field[1] });
  return r;
}
