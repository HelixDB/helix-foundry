import { useEffect, useMemo, useState, type ReactNode } from "react";
import {
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
import { Bot, KeyRound, Plus, Shapes, ShieldCheck, Users } from "lucide-react";
import { FOUNDER } from "../../../shared/deployment";
import { subgraphCount, trackEvent } from "../../analytics";
import type {
  CreateServiceCredentialResponse,
  FoundryPrincipal,
  FoundryTeam,
  ServiceCredential,
  WorkspaceMember,
} from "../../../shared/wfe";
import {
  CopyButton,
  Button,
  ButtonLink,
  ConfirmDialog,
  Dialog,
  EmptyState,
  Panel,
  RelativeTime,
  Segmented,
  SkeletonText,
  SourceLogo,
  TabPanel,
  Tabs,
  Tag,
  Toolbar,
  connectorLabel,
  formatRelative,
  plural,
  useTabParam,
} from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { shellRoles } from "../../workspaces";
import { connectorsQuery } from "../data/data-api";
import { documentSetQueries } from "../documents/documents-api";
import { setLabel } from "../documents/model";
import { ontologyQueries } from "../ontology/queries";
import {
  accessQuery,
  createKey,
  createTeam,
  deleteTeam,
  keysQuery,
  revokeKey,
  setGrants,
  setRestricted,
  sourcesQuery,
  updateTeam,
} from "./access-api";
import {
  addsSources,
  EVERYTHING,
  everythingNote,
  effectiveRefs,
  grantKey,
  grantsOf,
  heldGrants,
  heldSubgraphGrants,
  holdsEverything,
  leftOutBy,
  leftOutText,
  limitable,
  missingText,
  ontologyLimitOf,
  principalKey,
  readings,
  readsText,
  refOf,
  sameRefs,
  showsSubgraphs,
  subgraphGrantsLine,
  subgraphGrantsOf,
  subgraphHoldersLine,
  subgraphKey,
  holdsRawAccess,
  keyParam,
  newlyRestricted,
  restrictable,
  restrictedHoldingNothing,
  setOwners,
  sourcePermissions,
  SLACK_GRANT_NOTE,
  sourceState,
  sourceTree,
  syncedFrom,
  syncStatusOn,
  targetsOf,
  toggle,
  workflowsOffBy,
  workflowsOn,
  type Grant,
  type PickerAudience,
  type Principal,
  type SourceTree,
  type SubgraphRef,
} from "./access-model";
import { SubgraphGrants } from "./access-subgraphs";
import { DirectoryPanel, NoSourcesNudge } from "./access-directory";
import { membersQuery } from "./members";
import { initials, roleLabel } from "./people";
import { partnerApps } from "./partner-apps";
import { installsQuery } from "./partner-apps-api";
import { appCredentialIds } from "./partner-apps-model";
import { slackQuery } from "./slack-api";
import { errorText } from "../../api";

// Settings › Access (hosted, owners and admins): what agents, people and
// teams may read through source grants. A grant gives a connection (its
// tables now and later, and the sets its syncs write), one table, a
// document set, everything in the workspace (every connection, table and
// set, now and later), or People enrichment; whoever it is for reads the part of an
// ontology's current load those sources hold, and asks it questions, all of it
// once the load reads nothing else. Agents' keys reach Foundry only that way;
// a member restricted here sees only those ontologies, in Founder (the
// Analyst without it), Ontologies and Records; a team's members hold its grants. Sources are the limit: giving
// a member or a team any restricts them, taking them away leaves them restricted
// (it never gives anyone more), and only lifting it, with none left, undoes it.
// Everyone else sees what they saw before. Ontologies says who each is shared
// with. Each principal's Usage permission, on unless turned off here, lets
// it see the use cases of what it reads and record their runs: every run of an
// ontology it reads all of, else only its own. An agent's key may also have
// the Sync status permission (which connections synced and how it went), and
// a key or a restricted member may be limited to chosen ontologies, of those
// its sources give. A connection whose source
// reports its own permissions (Slack's channel membership) gives the
// restricted only what the source shares with their email, its tables' rows
// included; Source
// permissions says, per connection, when those were read and whom they
// match.

type Tab = "agents" | "people" | "teams" | "ontologies" | "sources";
const TABS: { id: Tab; label: string }[] = [
  // Outside agents' Helix MCP keys, apart from Foundry's own agents.
  { id: "agents", label: "Agent keys" },
  { id: "people", label: "People" },
  { id: "teams", label: "Teams" },
  { id: "ontologies", label: "Ontologies" },
  { id: "sources", label: "Source permissions" },
];

/**
 * What every part of the page reads of workspace `id`, with the names it
 * shows. The consent page (partner-authorize.tsx) reads the workspace it
 * approves an app for, which needn't be the one open.
 */
export function useAccessData(id: string) {
  const access = useQuery(accessQuery(id)),
    ontologies = useQuery(ontologyQueries.list(id)),
    connectors = useQuery(connectorsQuery(id)),
    sets = useQuery(documentSetQueries.list(id)),
    members = useInfiniteQuery(membersQuery(id));
  // Every member, for names and the People and Teams lists.
  useEffect(() => {
    if (members.hasNextPage && !members.isFetchingNextPage)
      void members.fetchNextPage();
  }, [members.hasNextPage, members.isFetchingNextPage]);
  const people = useMemo(
    () => (members.data?.pages || []).flatMap((p) => p.members || []),
    [members.data],
  );
  const names = useMemo(() => {
    const ontology = new Map(
        (ontologies.data?.ontologies || []).map((o) => [o.id, o.name || o.id]),
      ),
      connection = new Map(
        (connectors.data?.connectors || []).map((c) => [
          c.id,
          c.name || connectorLabel(c.kind),
        ]),
      ),
      set = new Map((sets.data || []).map((s) => [s.id, setLabel(s)]));
    return {
      ontology: (o: string) => ontology.get(o) || "An ontology",
      connection: (c: string) => connection.get(c) || "A deleted connection",
      set: (s: string) => set.get(s) || "A deleted set",
    };
  }, [ontologies.data, connectors.data, sets.data]);
  const failed = access.error || connectors.error || sets.error;
  return {
    access,
    ontologies,
    connectors,
    sets,
    members,
    people,
    names,
    loading: access.isPending || connectors.isPending || sets.isPending,
    failed,
    retry: () =>
      void Promise.all([
        access.refetch(),
        connectors.refetch(),
        sets.refetch(),
      ]),
  };
}
export type AccessData = ReturnType<typeof useAccessData>;

/** "Reads Customer contracts, part of Renewals", or that it reads nothing yet. */
export function readsLine(data: AccessData, principal: Principal) {
  const access = data.access.data || {};
  const reads = readsText(
      readings(access, heldGrants(access, principal), principal),
      data.names.ontology,
    ),
    // Its own subgraph grants, a team's members holding the team's.
    by = subgraphGrantsLine(
      subgraphGrantsOf(access.subgraphGrants || [], principal),
      data.names.ontology,
    );
  const limit = ontologyLimitOf(access, principal);
  return [
    reads,
    by,
    limit && `limited to ${plural(limit.length, "ontology", "ontologies")}`,
  ]
    .filter(Boolean)
    .join(" · ");
}

// What being restricted takes, said wherever saving restricts someone:
// with everything in the workspace, only what no source gives.
const restrictionCost = (grants: readonly Grant[]) =>
  holdsEverything(grants)
    ? "They keep every connection and document set, now and later, but lose People enrichment unless it’s chosen, and Connectors, Settings and making ontologies, and taking these sources away later doesn’t bring those back: that takes lifting the restriction under People."
    : "They lose the rest of each ontology’s schema, other connections and other documents, and taking these sources away later doesn’t bring those back: that takes lifting the restriction under People.";

/** One source of the editor: its box, and what it is. */
function SourceCheck({
  state,
  onToggle,
  children,
  coveredBy,
}: {
  state: "chosen" | "covered" | "off";
  onToggle: () => void;
  children: ReactNode;
  coveredBy?: string;
}) {
  return (
    <label
      className="checkbox wk-access-source"
      title={state === "covered" ? `Shared with ${coveredBy}` : undefined}
    >
      <input
        type="checkbox"
        checked={state !== "off"}
        disabled={state === "covered"}
        onChange={onToggle}
      />
      {children}
    </label>
  );
}

/** What a connection's grant gives, said beside it. */
const connectionNote = (audience: PickerAudience, follows: boolean) =>
  audience === "app"
    ? `every table it syncs and every document set it owns, including ones added later${follows ? "; only what the source shares with everyone" : ""}`
    : !follows
      ? "all of it, now and later"
      : audience === "people"
        ? SLACK_GRANT_NOTE
        : "only what the source shares with everyone, now and later";

/**
 * The workspace's sources as checkboxes, controlled: everything in the
 * workspace, then each connection with its tables and the sets its syncs
 * write, the sets people made, and People enrichment. Choosing one of
 * those replaces everything, and everything replaces them (toggle). A
 * table or set its connection's grant covers shows chosen and can't be
 * changed on its own. `follows` are the connections that follow their
 * sources' permissions. `advanced` puts the sources one by one, People
 * enrichment among them, under a disclosure, Advanced, open at first only
 * while one of them is chosen.
 */
export function SourcePicker({
  tree,
  follows,
  chosen,
  onChange,
  audience,
  disabled,
  advanced,
}: {
  tree: SourceTree;
  follows: ReadonlySet<string | undefined>;
  chosen: readonly Grant[];
  onChange: (chosen: Grant[]) => void;
  audience: PickerAudience;
  disabled?: boolean;
  advanced?: boolean;
}) {
  const flip = (g: Grant) => onChange(toggle(chosen, g));
  const state = (g: Grant, owner?: string) => sourceState(chosen, g, owner);
  const [open, setOpen] = useState(() =>
    chosen.some((g) => g.kind !== "workspace"),
  );
  const each = (
    <>
      {tree.connections.length > 0 && (
        <ul aria-label="Connections">
          {tree.connections.map((c) => {
            const connection: Grant = {
              kind: "connector",
              connectorId: c.id,
            };
            return (
              <li key={c.id}>
                <SourceCheck
                  state={state(connection)}
                  onToggle={() => flip(connection)}
                >
                  <span aria-hidden>
                    <SourceLogo source={c.kind} size={18} />
                  </span>
                  <span>
                    {c.name}
                    <small>
                      {" · "}
                      {connectionNote(audience, follows.has(c.id))}
                    </small>
                  </span>
                </SourceCheck>
                {(c.tables.length > 0 || c.sets.length > 0) && (
                  <ul
                    className="wk-access-nested"
                    aria-label={`${c.name} tables and sets`}
                  >
                    {c.tables.map((t) => {
                      const table: Grant = {
                        kind: "table",
                        connectorId: c.id,
                        table: t,
                      };
                      return (
                        <li key={grantKey(table)}>
                          <SourceCheck
                            state={state(table)}
                            coveredBy={c.name}
                            onToggle={() => flip(table)}
                          >
                            <span className="hf-mono">{t}</span>
                          </SourceCheck>
                        </li>
                      );
                    })}
                    {c.sets.map((s) => {
                      const set: Grant = { kind: "set", setId: s.id };
                      return (
                        <li key={s.id}>
                          <SourceCheck
                            state={state(set, c.id)}
                            coveredBy={c.name}
                            onToggle={() => flip(set)}
                          >
                            {c.name} / {s.name}
                          </SourceCheck>
                        </li>
                      );
                    })}
                  </ul>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {tree.sets.length > 0 && (
        <ul aria-label="Document sets">
          {tree.sets.map((s) => {
            const set: Grant = { kind: "set", setId: s.id };
            return (
              <li key={s.id}>
                <SourceCheck state={state(set)} onToggle={() => flip(set)}>
                  {s.name}
                  <small> · documents</small>
                </SourceCheck>
              </li>
            );
          })}
        </ul>
      )}
      <ul aria-label="Other sources">
        <li>
          <SourceCheck
            state={state({ kind: "enrichment" })}
            onToggle={() => flip({ kind: "enrichment" })}
          >
            People enrichment
            <small> · profiles a load looked up</small>
          </SourceCheck>
        </li>
      </ul>
    </>
  );
  return (
    <fieldset className="wk-access-sources" disabled={disabled}>
      <legend>Sources</legend>
      <ul aria-label="Everything">
        <li>
          <SourceCheck
            state={state(EVERYTHING)}
            onToggle={() => flip(EVERYTHING)}
          >
            <span>
              Everything in the workspace
              <small> · {everythingNote(audience)}</small>
            </span>
          </SourceCheck>
        </li>
      </ul>
      {advanced ? (
        <details
          className="wk-access-advanced"
          open={open}
          onToggle={(e) => setOpen(e.currentTarget.open)}
        >
          <summary>Advanced</summary>
          <p className="wk-note">
            Choose sources one by one instead, or add People enrichment.
          </p>
          {each}
        </details>
      ) : (
        each
      )}
    </fieldset>
  );
}

/**
 * A principal's sources: the workspace's connections (each with its tables
 * and the sets its syncs write), the sets people made and People
 * enrichment, saved as one PUT; then the ontologies its grants (a member's
 * teams' too) cover, what each other one lacks, and its permissions: Usage,
 * a key's Sync status, and which ontologies it is limited to.
 */
export function GrantsDialog({
  data,
  principal,
  name,
  onClose,
}: {
  data: AccessData;
  principal: Principal;
  name: string;
  onClose: () => void;
}) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient();
  const access = data.access.data || {},
    saved = grantsOf(access.grants || [], principal),
    savedWorkflows = workflowsOn(access, principal),
    savedSyncStatus = syncStatusOn(access, principal),
    savedLimit = ontologyLimitOf(access, principal),
    offBy = workflowsOffBy(access, principal);
  // Its subgraph grants: those picked one by one, and the picks whose used
  // subgraphs go with them ("Also grant the subgraphs it uses").
  const savedRefs = subgraphGrantsOf(
    access.subgraphGrants || [],
    principal,
  ).map(refOf);
  const [chosen, setChosen] = useState<Grant[]>(saved),
    [picks, setPicks] = useState<SubgraphRef[]>(savedRefs),
    [alsoUses, setAlsoUses] = useState<Set<string>>(new Set()),
    [workflows, setWorkflows] = useState(savedWorkflows),
    [syncStatus, setSyncStatus] = useState(savedSyncStatus),
    // The ontologies it is limited to; undefined while none limits it.
    [limit, setLimit] = useState(savedLimit),
    [pending, setPending] = useState(false),
    [confirming, setConfirming] = useState(false),
    [error, setError] = useState("");
  const tree = sourceTree(
      data.connectors.data?.connectors || [],
      data.sets.data || [],
    ),
    owners = setOwners(data.sets.data || []);
  // The connections that follow their sources' permissions, once read.
  const sources = useQuery(sourcesQuery(id)),
    follows = new Set((sources.data || []).map((a) => a.connectorId));
  const key = (gs: readonly Grant[]) =>
    targetsOf(gs, owners)
      .map((t) => JSON.stringify(t))
      .sort()
      .join();
  const refs = effectiveRefs(access, picks, alsoUses),
    refsChanged = !sameRefs(refs, savedRefs),
    // A ref it doesn't hold yet: what confining them is checked for.
    addsRefs = refs.some(
      (r) => !savedRefs.some((x) => subgraphKey(x) === subgraphKey(r)),
    );
  // Sources are the limit: giving them restricts whoever isn't yet, so say so first.
  // A subgraph grant restricts as a source grant does.
  const holds = chosen.length > 0 || refs.length > 0;
  const canLimit = limitable(access, principal, holds),
    limitKey = (ids?: readonly string[]) => ids && [...ids].sort().join(),
    limitChanged = canLimit && limitKey(limit) !== limitKey(savedLimit);
  const dirty =
    key(chosen) !== key(saved) ||
    workflows !== savedWorkflows ||
    syncStatus !== savedSyncStatus ||
    limitChanged ||
    refsChanged;
  const teams =
    principal.kind === "KIND_USER"
      ? (access.teams || []).filter((t) =>
          t.memberUserIds?.includes(principal.id),
        )
      : [];
  const all = readings(access, heldGrants(access, principal), principal),
    reads = all.filter((r) => r.reach !== "none"),
    lacks = all.filter((r) => r.reach === "none");
  const save = async () => {
    setPending(true);
    setError("");
    try {
      // Sent only when changed: left out, they stay as they are.
      await setGrants(id, principal, targetsOf(chosen, owners), {
        ...(workflows !== savedWorkflows && { workflows }),
        ...(syncStatus !== savedSyncStatus && { syncStatus }),
        ...(limitChanged && {
          ontologyLimit: limit
            ? { only: { ontologyIds: limit } }
            : { none: {} },
        }),
        ...(refsChanged && { subgraphGrants: { refs } }),
      });
      if (refsChanged && refs.length)
        trackEvent("subgraph_access_saved", {
          count: subgraphCount(refs.length),
          uses_ticked: picks.some((r) => alsoUses.has(subgraphKey(r))),
        });
      await qc.invalidateQueries({ queryKey: accessQuery(id).queryKey });
      notify(`Saved what ${name} can read.`);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setConfirming(false);
      setPending(false);
    }
  };
  const restricting = holds
      ? newlyRestricted(access, data.people, principal)
      : [],
    // A team's members not read yet: it can't name them, but still asks.
    unnamed =
      holds &&
      principal.kind === "KIND_TEAM" &&
      (data.members.isPending ||
        !!data.members.error ||
        data.members.hasNextPage),
    // A synced team leaves out whom new sources can't confine, so say that too.
    leaving =
      addsSources(saved, chosen) || addsRefs
        ? leftOutBy(access, data.people, principal)
        : [],
    restricts = restricting.length > 0 || unnamed;
  const leavingText =
    leaving.length > 0
      ? `${leaving.map(nameOf).join(", ")} ${leaving.length > 1 ? "are" : "is"} left out of the team while it holds sources: they write a project or query its databases outside Foundry, which its sources can’t confine.`
      : "";
  return (
    <>
      {confirming && (
        <ConfirmDialog
          title={
            principal.kind !== "KIND_TEAM"
              ? `Restrict ${name}?`
              : unnamed
                ? `Restrict the members of ${name}?`
                : restricting.length > 0
                  ? `Restrict ${plural(restricting.length, "member")} of ${name}?`
                  : leaving.length === 1
                    ? `Leave ${nameOf(leaving[0]!)} out of ${name}?`
                    : `Leave ${plural(leaving.length, "member")} out of ${name}?`
          }
          description={
            principal.kind !== "KIND_TEAM"
              ? `They’ll see only what these sources hold. ${restrictionCost(chosen)}`
              : [
                  restricts &&
                    `${unnamed ? "Its members" : restricting.map(nameOf).join(", ")} will see only what the team’s sources hold.`,
                  leavingText,
                  restricts && restrictionCost(chosen),
                ]
                  .filter(Boolean)
                  .join(" ")
          }
          confirmLabel={restricts ? "Save and restrict" : "Save"}
          pending={pending}
          onConfirm={() => void save()}
          onCancel={() => setConfirming(false)}
        />
      )}
      <Dialog
        title={`Sources for ${name}`}
        description="What these sources hold of an ontology’s current load is shared; all of it, once everything it reads is chosen here."
        size="lg"
        onClose={onClose}
        footer={
          <>
            <Button onClick={onClose}>Close</Button>
            <Button
              variant="primary"
              pending={pending}
              disabled={!dirty}
              onClick={() =>
                restricts || leaving.length > 0
                  ? setConfirming(true)
                  : void save()
              }
            >
              Save
            </Button>
          </>
        }
      >
        <div className="wk-access-grants" data-replay-block>
          <div className="wk-access-pickers">
            {showsSubgraphs(access, principal) && (
              <SubgraphGrants
                access={access}
                principal={principal}
                picks={picks}
                alsoUses={alsoUses}
                granted={refs}
                names={data.names}
                onPicks={setPicks}
                onAlsoUses={setAlsoUses}
              />
            )}
            <SourcePicker
              tree={tree}
              follows={follows}
              chosen={chosen}
              onChange={setChosen}
              audience={
                principal.kind === "KIND_SERVICE_CREDENTIAL" ? "key" : "people"
              }
            />
          </div>
          <section className="wk-access-reads" aria-labelledby="access-reads">
            <h4 id="access-reads">Can read</h4>
            {reads.length ? (
              <ul aria-labelledby="access-reads" className="wk-access-lacks">
                {reads.map((r) => (
                  <li key={r.ontologyId}>
                    {r.reach === "all" ? (
                      data.names.ontology(r.ontologyId)
                    ) : (
                      <>
                        <strong>{data.names.ontology(r.ontologyId)}</strong>
                        <small>
                          Part of it: not{" "}
                          {missingText(r.missing, data.names).join(", ")}
                        </small>
                      </>
                    )}
                  </li>
                ))}
              </ul>
            ) : (
              <p className="wk-note">
                {savedLimit
                  ? "Nothing yet: none of the ontologies it’s limited to reads any of what is saved."
                  : "Nothing yet: no ontology’s current load reads any of what is saved."}
              </p>
            )}
            {lacks.length > 0 && (
              <>
                <h4 id="access-lacks">Can’t read yet</h4>
                <ul aria-labelledby="access-lacks" className="wk-access-lacks">
                  {lacks.map((r) => (
                    <li key={r.ontologyId}>
                      <strong>{data.names.ontology(r.ontologyId)}</strong>
                      <small>
                        {r.missing.uncoverable
                          ? "Load again to share"
                          : `Reads ${missingText(r.missing, data.names).join(", ")}`}
                      </small>
                    </li>
                  ))}
                </ul>
              </>
            )}
            <p className="wk-note">
              Ontologies show here once they’re loaded.
              {teams.length > 0 &&
                ` Also holds what ${teams.map((t) => t.name).join(", ")} ${teams.length > 1 ? "are" : "is"} given.`}
            </p>
            <h4 id="access-permissions">Permissions</h4>
            <ul
              aria-labelledby="access-permissions"
              className="wk-access-lacks"
            >
              <li>
                <label className="checkbox wk-access-source">
                  <input
                    type="checkbox"
                    checked={workflows}
                    onChange={() => setWorkflows((w) => !w)}
                  />
                  <span>
                    Usage
                    <small>
                      {" "}
                      · use cases and their runs: every run of an ontology it
                      can read all of, else only the runs it started
                    </small>
                  </span>
                </label>
              </li>
              {principal.kind === "KIND_SERVICE_CREDENTIAL" && (
                <li>
                  <label className="checkbox wk-access-source">
                    <input
                      type="checkbox"
                      checked={syncStatus}
                      onChange={() => setSyncStatus((on) => !on)}
                    />
                    <span>
                      Sync status
                      <small>
                        {" "}
                        · when the connections chosen whole last synced and what
                        went wrong; it starts and changes no sync
                      </small>
                    </span>
                  </label>
                </li>
              )}
              {canLimit && (
                <li>
                  <label className="checkbox wk-access-source">
                    <input
                      type="checkbox"
                      checked={!!limit}
                      disabled={!data.ontologies.data}
                      onChange={() =>
                        setLimit(
                          limit
                            ? undefined
                            : savedLimit || reads.map((r) => r.ontologyId),
                        )
                      }
                    />
                    <span>
                      Only chosen ontologies
                      <small>
                        {" "}
                        · it reads no other, whatever its sources hold, nor one
                        made later
                      </small>
                    </span>
                  </label>
                  {limit && (
                    <ul aria-label="Chosen ontologies">
                      {(data.ontologies.data?.ontologies || []).map((o) => (
                        <li key={o.id}>
                          <SourceCheck
                            state={limit.includes(o.id) ? "chosen" : "off"}
                            onToggle={() =>
                              setLimit(
                                limit.includes(o.id)
                                  ? limit.filter((x) => x !== o.id)
                                  : [...limit, o.id],
                              )
                            }
                          >
                            {data.names.ontology(o.id)}
                          </SourceCheck>
                        </li>
                      ))}
                    </ul>
                  )}
                </li>
              )}
            </ul>
            {canLimit &&
              limit &&
              !data.ontologies.data?.ontologies?.some((o) =>
                limit.includes(o.id),
              ) && (
                <p className="wk-note">
                  No ontology chosen: it can’t read any.
                </p>
              )}
            {offBy.length > 0 && (
              <p className="wk-note">
                Off for them anyway while {offBy.map((t) => t.name).join(", ")}{" "}
                {offBy.length > 1 ? "have" : "has"} it off.
              </p>
            )}
          </section>
        </div>
        {error && (
          <p role="alert" className="hf-form-error">
            {error}
          </p>
        )}
      </Dialog>
    </>
  );
}

/**
 * A row of a list of principals: who, what they read, and their actions;
 * `notes` are quiet lines under it, wrapped rather than cut short.
 */
function Row({
  icon,
  title,
  tags,
  lines,
  notes,
  actions,
}: {
  icon: ReactNode;
  title: string;
  tags?: ReactNode;
  lines: ReactNode;
  notes?: string[];
  actions: ReactNode;
}) {
  return (
    <li className="wk-member" aria-label={title}>
      <span className="hf-avatar" aria-hidden>
        {icon}
      </span>
      <div className="wk-member-text">
        <strong>
          {title}
          {tags}
        </strong>
        <small>{lines}</small>
        {notes?.filter(Boolean).map((n) => (
          <small key={n} className="wk-access-note">
            {n}
          </small>
        ))}
      </div>
      <div className="wk-access-actions">{actions}</div>
    </li>
  );
}

// ---------------------------------------------------------------- agents

function NewKeyDialog({ onClose }: { onClose: () => void }) {
  const { id } = useWorkspace(),
    qc = useQueryClient();
  const [name, setName] = useState(""),
    [made, setMade] = useState<CreateServiceCredentialResponse>(),
    [pending, setPending] = useState(false),
    [error, setError] = useState("");
  return (
    <Dialog
      title={
        made ? `Key for ${made.credential?.name || name}` : "New agent key"
      }
      description={
        made
          ? "Copy it now: Foundry shows it once."
          : "A key reads only the ontologies its sources cover, through the Helix MCP."
      }
      size="sm"
      onClose={onClose}
    >
      {made ? (
        <div className="wk-pad wk-access-token" data-replay-block>
          <label className="hf-field">
            <span>Key</span>
            <div className="wk-access-copy">
              <input
                readOnly
                type="password"
                autoComplete="off"
                className="hf-mono"
                aria-label="Agent key"
                value={made.token || ""}
              />
              <CopyButton
                size="sm"
                variant="ghost"
                text={made.token || ""}
                what="the key"
                aria-label="Copy agent key"
              >
                Copy
              </CopyButton>
            </div>
            <small>
              Put it in your agent’s environment, never in a chat. Then choose
              its sources.
            </small>
          </label>
          <div className="hf-form-actions">
            <Button variant="primary" data-autofocus onClick={onClose}>
              Done
            </Button>
          </div>
        </div>
      ) : (
        <form
          onSubmit={async (e) => {
            e.preventDefault();
            setPending(true);
            setError("");
            try {
              setMade(await createKey(id, name.trim()));
              await qc.invalidateQueries({ queryKey: keysQuery(id).queryKey });
            } catch (err) {
              setError(errorText(err));
            } finally {
              setPending(false);
            }
          }}
        >
          <label className="hf-field">
            <span>Name</span>
            <input
              required
              data-autofocus
              autoComplete="off"
              maxLength={100}
              placeholder="Support agent"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </label>
          {error && (
            <p role="alert" className="hf-form-error">
              {error}
            </p>
          )}
          <div className="hf-form-actions">
            <Button onClick={onClose}>Cancel</Button>
            <Button
              type="submit"
              variant="primary"
              pending={pending}
              disabled={!name.trim()}
            >
              Create key
            </Button>
          </div>
        </form>
      )}
    </Dialog>
  );
}

function AgentsPanel({
  data,
  opening,
  onOpened,
}: {
  data: AccessData;
  // The key a link opens the sources of (?principal=), once the keys are read.
  opening: string | null;
  onOpened: () => void;
}) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient();
  const keys = useQuery(keysQuery(id));
  // Helix Foundry's Slack bot's key: turned off in Connectors › Slack, not
  // revoked here.
  const slack = useQuery({ ...slackQuery(id), retry: false }).data;
  const botMode =
      slack?.kind === "installed" && slack.mode.kind === "bot"
        ? slack.mode
        : null,
    bot = botMode?.credentialId ?? null;
  const [making, setMaking] = useState(false),
    [editing, setEditing] = useState<ServiceCredential>(),
    [revoking, setRevoking] = useState<ServiceCredential>(),
    [pending, setPending] = useState(false);
  // A connected app's key is its install's, shown in Settings › Connected
  // apps. While the installs can't be read, every key shows here.
  const installs = useQuery({
      ...installsQuery(id),
      enabled: partnerApps,
      retry: false,
    }),
    apps = appCredentialIds(installs.data || []);
  const unrevoked = (keys.data || []).filter((k) => !k.revokedAt),
    live = unrevoked.filter((k) => !apps.has(k.id)),
    appKeys = unrevoked.length - live.length;
  useEffect(() => {
    if (!opening || !keys.data) return;
    const k = live.find((k) => k.id === opening);
    if (k) setEditing(k);
    else notify("That agent key was revoked.", true);
    onOpened();
  }, [opening, keys.data]);
  const revoke = async (k: ServiceCredential) => {
    setPending(true);
    try {
      await revokeKey(id, k.id);
      await Promise.all([
        qc.invalidateQueries({ queryKey: keysQuery(id).queryKey }),
        qc.invalidateQueries({ queryKey: accessQuery(id).queryKey }),
      ]);
      notify(`Revoked ${k.name || "the key"}.`);
      setRevoking(undefined);
    } catch (e) {
      notify(errorText(e), true);
    } finally {
      setPending(false);
    }
  };
  const principal = (k: ServiceCredential): Principal => ({
    kind: "KIND_SERVICE_CREDENTIAL",
    id: k.id,
  });
  return (
    <>
      <Panel
        title="Agent keys"
        subtitle="Keys your agents use through the Helix MCP. A key reads and asks only the ontologies its sources cover."
        actions={
          <Button
            variant="primary"
            size="sm"
            icon={Plus}
            onClick={() => setMaking(true)}
          >
            New key
          </Button>
        }
        padded={false}
      >
        {keys.isPending || (partnerApps && installs.isPending) ? (
          <div className="wk-pad">
            <SkeletonText lines={2} />
          </div>
        ) : keys.error ? (
          <div className="wk-pad">
            <p role="alert" className="hf-form-error">
              {errorText(keys.error)}
            </p>
            <Button size="sm" onClick={() => void keys.refetch()}>
              Retry
            </Button>
          </div>
        ) : live.length ? (
          <ul className="wk-members" aria-label="Agent keys" data-replay-block>
            {live.map((k) => (
              <Row
                key={k.id}
                icon={<Bot size={15} />}
                title={k.name || k.id}
                tags={k.id === bot && <Tag>Slack bot</Tag>}
                notes={
                  k.id === bot
                    ? [
                        botMode?.scope === "workspace"
                          ? "Helix Foundry’s shared bot in Slack reads everything in this workspace, whatever this key is given; Connectors › Slack limits it to its sources. Turn bot mode off there to retire it."
                          : "Helix Foundry’s shared bot in Slack reads what this key is given. Turn bot mode off in Connectors › Slack to retire it.",
                      ]
                    : undefined
                }
                lines={
                  <>
                    <span className="hf-mono">{k.tokenPrefix}…</span>
                    {k.timestamps?.createdAt && (
                      <RelativeTime
                        value={k.timestamps.createdAt}
                        prefix=" · made "
                      />
                    )}
                    {" · "}
                    {readsLine(data, principal(k))}
                  </>
                }
                actions={
                  <>
                    <Button
                      size="sm"
                      data-track="access-sources"
                      aria-label={`Sources for ${k.name || k.id}`}
                      onClick={() => setEditing(k)}
                    >
                      Sources
                    </Button>
                    {k.id === bot ? (
                      <ButtonLink
                        size="sm"
                        variant="ghost"
                        to={paths.dataCategory("slack")}
                      >
                        Connectors › Slack
                      </ButtonLink>
                    ) : (
                      <Button
                        size="sm"
                        variant="ghost"
                        aria-label={`Revoke ${k.name || k.id}`}
                        onClick={() => setRevoking(k)}
                      >
                        Revoke
                      </Button>
                    )}
                  </>
                }
              />
            ))}
          </ul>
        ) : (
          <EmptyState
            size="sm"
            icon={KeyRound}
            title="No agent keys yet"
            text="Make one for each agent, then choose what it reads."
          />
        )}
        {appKeys > 0 && (
          <p className="wk-note wk-pad">
            {appKeys > 1
              ? `${appKeys} connected apps read through keys of their own`
              : "A connected app reads through a key of its own"}
            , in{" "}
            <Link to={paths.settings("apps")}>Settings › Connected apps</Link>.
          </p>
        )}
      </Panel>
      {making && <NewKeyDialog onClose={() => setMaking(false)} />}
      {editing && (
        <GrantsDialog
          data={data}
          principal={principal(editing)}
          name={editing.name || editing.id}
          onClose={() => setEditing(undefined)}
        />
      )}
      {revoking && (
        <ConfirmDialog
          title={
            revoking.name ? `Revoke “${revoking.name}”?` : "Revoke this key?"
          }
          description="An agent using it stops reaching Helix at once, and its sources go with it."
          confirmLabel="Revoke key"
          permanent
          tone="danger"
          pending={pending}
          onConfirm={() => revoke(revoking)}
          onCancel={() => setRevoking(undefined)}
        />
      )}
    </>
  );
}

// ---------------------------------------------------------------- people

const roleOf = (m: WorkspaceMember) =>
  shellRoles[m.role || "WORKSPACE_ROLE_UNSPECIFIED"] ?? "member";
const rank = { owner: 0, admin: 1, member: 2 };
const nameOf = (m: WorkspaceMember) =>
  m.user?.displayName || m.user?.email || "Unknown user";

function RestrictSwitch({
  member,
  restricted,
  holdsSources,
}: {
  member: WorkspaceMember;
  restricted: boolean;
  // Holding sources is what restricts them, so it can't be lifted until they go.
  holdsSources: boolean;
}) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient(),
    [pending, setPending] = useState(false),
    // Shown as asked at once; back as it was if the WFE refuses.
    [shown, setShown] = useState(restricted);
  useEffect(() => setShown(restricted), [restricted]);
  const can = restrictable(member);
  const name = nameOf(member);
  const held = restricted && holdsSources,
    why = held
      ? "Holds sources, their own or a team’s. Take those away first."
      : can.ok
        ? undefined
        : can.why;
  const flip = async (on: boolean) => {
    setPending(true);
    setShown(on);
    try {
      await setRestricted(id, member.user?.id || "", on);
      await qc.invalidateQueries({ queryKey: accessQuery(id).queryKey });
      notify(
        on
          ? `${name} now sees only what their sources cover.`
          : `${name} sees everything again.`,
      );
    } catch (e) {
      setShown(restricted);
      notify(errorText(e), true);
    } finally {
      setPending(false);
    }
  };
  return (
    <label className="checkbox wk-access-switch" title={why}>
      <input
        type="checkbox"
        role="switch"
        data-track="access-restrict"
        aria-label={`Restrict ${name}`}
        aria-description={why}
        checked={shown}
        disabled={pending || held || (!can.ok && !restricted)}
        onChange={(e) => void flip(e.target.checked)}
      />
      Restricted
    </label>
  );
}

/** Lifts a restriction in one click, for a member who holds no sources. */
function LiftButton({ member }: { member: WorkspaceMember }) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient(),
    [pending, setPending] = useState(false);
  const name = nameOf(member);
  const lift = async () => {
    setPending(true);
    try {
      await setRestricted(id, member.user?.id || "", false);
      await qc.invalidateQueries({ queryKey: accessQuery(id).queryKey });
      notify(`${name} sees everything again.`);
    } catch (e) {
      notify(errorText(e), true);
    } finally {
      setPending(false);
    }
  };
  return (
    <Button
      size="sm"
      data-track="access-lift"
      aria-label={`Lift the restriction on ${name}`}
      pending={pending}
      onClick={() => void lift()}
    >
      Lift
    </Button>
  );
}

type PeopleFilter = "everyone" | "idle";

function PeoplePanel({ data }: { data: AccessData }) {
  const { user } = useWorkspace(),
    [editing, setEditing] = useState<WorkspaceMember>(),
    [filter, setFilter] = useState<PeopleFilter>("everyone");
  const restricted = new Set(data.access.data?.restrictedUserIds || []);
  // Restricted with nothing left to read: what leaving a team keeps them.
  const idle = restrictedHoldingNothing(data.access.data || {}, data.people);
  const list = [...(filter === "idle" ? idle : data.people)].sort(
    (a, b) =>
      rank[roleOf(a)] - rank[roleOf(b)] || nameOf(a).localeCompare(nameOf(b)),
  );
  const principal = (m: WorkspaceMember): Principal => ({
    kind: "KIND_USER",
    id: m.user?.id || "",
  });
  return (
    <>
      <Toolbar className="wk-access-filter">
        <Segmented
          label="Show"
          value={filter}
          onChange={(v) => setFilter(v as PeopleFilter)}
          options={[
            { value: "everyone", label: "Everyone" },
            {
              value: "idle",
              label: "Restricted, holds nothing",
              count: idle.length,
            },
          ]}
        />
      </Toolbar>
      <Panel
        title="People"
        subtitle={`Giving a member sources restricts them to what those hold, in ${FOUNDER ? "Founder" : "Analyst"}, Ontologies and Records, and hides everything else. Members who aren’t restricted see everything.`}
        padded={false}
      >
        {data.members.isPending ? (
          <div className="wk-pad">
            <SkeletonText lines={3} />
          </div>
        ) : data.members.error ? (
          <div className="wk-pad">
            <p role="alert" className="hf-form-error">
              {errorText(data.members.error)}
            </p>
            <Button size="sm" onClick={() => void data.members.refetch()}>
              Retry
            </Button>
          </div>
        ) : filter === "idle" && !list.length ? (
          <EmptyState
            size="sm"
            icon={Users}
            title="No one to lift"
            text="Everyone restricted holds sources, their own or a team’s."
          />
        ) : filter === "idle" ? (
          <ul
            className="wk-members"
            aria-label="Restricted, holds nothing"
            data-replay-block
          >
            {list.map((m, i) => (
              <Row
                key={m.id || m.user?.id || i}
                icon={initials(nameOf(m))}
                title={nameOf(m)}
                lines="Restricted, with no sources of their own or a team’s, so reads nothing"
                actions={<LiftButton member={m} />}
              />
            ))}
          </ul>
        ) : (
          <ul className="wk-members" aria-label="People" data-replay-block>
            {list.map((m, i) => {
              const role = roleOf(m),
                can = restrictable(m),
                // A restriction applies only while their role is member.
                isRestricted =
                  role === "member" && restricted.has(m.user?.id || ""),
                held = heldGrants(data.access.data || {}, principal(m)),
                // A subgraph grant is a source held, giving anything or not.
                holds =
                  held.length > 0 ||
                  heldSubgraphGrants(data.access.data || {}, principal(m))
                    .length > 0;
              return (
                <Row
                  key={m.id || m.user?.id || i}
                  icon={initials(nameOf(m))}
                  title={nameOf(m)}
                  tags={
                    <>
                      {m.user?.id === user.id && <Tag>You</Tag>}
                      <Tag tone={role === "member" ? "neutral" : "accent"}>
                        {roleLabel[role]}
                      </Tag>
                      {isRestricted && holdsRawAccess(m) && (
                        <Tag tone="warning">Raw access</Tag>
                      )}
                    </>
                  }
                  lines={
                    isRestricted ? (
                      <>
                        {readsLine(data, principal(m))}
                        {holdsRawAccess(m) &&
                          (data.access.data?.subgraphGrantsOn
                            ? ". Helix refuses their direct queries of ontologies’ databases while they’re restricted. A database API key or project write access they hold isn’t limited: take it away in the Helix dashboard."
                            : ". Also writes a project or queries its databases outside Foundry, which this doesn’t limit: take that away in the Helix dashboard.")}
                      </>
                    ) : can.ok ? (
                      "Sees everything"
                    ) : (
                      can.why
                    )
                  }
                  actions={
                    role === "member" && (
                      <>
                        <RestrictSwitch
                          member={m}
                          restricted={isRestricted}
                          holdsSources={holds}
                        />
                        <Button
                          size="sm"
                          data-track="access-sources"
                          aria-label={`Sources for ${nameOf(m)}`}
                          // One who can't be confined is given none, but can lose what they hold.
                          disabledReason={
                            !can.ok && !holds ? can.why : undefined
                          }
                          title={can.ok || !holds ? undefined : can.why}
                          onClick={() => setEditing(m)}
                        >
                          Sources
                        </Button>
                      </>
                    )
                  }
                />
              );
            })}
          </ul>
        )}
      </Panel>
      {editing && (
        <GrantsDialog
          data={data}
          principal={principal(editing)}
          name={nameOf(editing)}
          onClose={() => setEditing(undefined)}
        />
      )}
    </>
  );
}

// ---------------------------------------------------------------- teams

function TeamDialog({
  data,
  team,
  onClose,
}: {
  data: AccessData;
  // The team to rename and change, or none for a new one.
  team?: FoundryTeam;
  onClose: () => void;
}) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient();
  const [name, setName] = useState(team?.name || ""),
    [members, setMembers] = useState(new Set(team?.memberUserIds || [])),
    [pending, setPending] = useState(false),
    [confirming, setConfirming] = useState(false),
    [error, setError] = useState("");
  const people = [...data.people].sort((a, b) =>
    nameOf(a).localeCompare(nameOf(b)),
  );
  // Joining a team that holds sources restricts whoever isn't yet.
  const access = data.access.data || {},
    teamGrants = team
      ? grantsOf(access.grants || [], { kind: "KIND_TEAM", id: team.id || "" })
      : [],
    // Its subgraph grants restrict whoever joins as its source grants do.
    teamSubgraphs = team
      ? subgraphGrantsOf(access.subgraphGrants || [], {
          kind: "KIND_TEAM",
          id: team.id || "",
        })
      : [],
    joining =
      team && (teamGrants.length > 0 || teamSubgraphs.length > 0)
        ? people.filter((m) => {
            const userId = m.user?.id || "";
            return (
              m.role === "WORKSPACE_ROLE_MEMBER" &&
              members.has(userId) &&
              !team.memberUserIds?.includes(userId) &&
              !access.restrictedUserIds?.includes(userId)
            );
          })
        : [];
  const save = async () => {
    setPending(true);
    setError("");
    const body = { name: name.trim(), memberUserIds: [...members] };
    try {
      if (team) await updateTeam(id, team.id || "", body);
      else await createTeam(id, body);
      await qc.invalidateQueries({ queryKey: accessQuery(id).queryKey });
      notify(team ? `Saved ${body.name}.` : `Made ${body.name}.`);
      onClose();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setConfirming(false);
      setPending(false);
    }
  };
  return (
    <>
      {confirming && (
        <ConfirmDialog
          title={
            joining.length === 1
              ? `Restrict ${nameOf(joining[0]!)}?`
              : `Restrict ${plural(joining.length, "member")}?`
          }
          description={`${joining.map(nameOf).join(", ")} will see only what ${team?.name || "the team"}’s sources hold. ${restrictionCost(teamGrants)}`}
          confirmLabel="Save and restrict"
          pending={pending}
          onConfirm={() => void save()}
          onCancel={() => setConfirming(false)}
        />
      )}
      <Dialog
        title={team ? `Edit ${team.name}` : "New team"}
        description="A team’s members read what the team is given. Once it has sources, anyone on it is restricted to what they hold, and stays so after leaving."
        size="sm"
        onClose={onClose}
      >
        <form
          data-replay-block
          onSubmit={(e) => {
            e.preventDefault();
            if (joining.length > 0) setConfirming(true);
            else void save();
          }}
        >
          <label className="hf-field">
            <span>Name</span>
            <input
              required
              data-autofocus
              autoComplete="off"
              maxLength={120}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </label>
          <fieldset className="wk-access-sources">
            <legend>Members</legend>
            <ul aria-label="Team members">
              {people.map((m) => {
                const userId = m.user?.id || "";
                return (
                  <li key={userId}>
                    <label className="checkbox wk-access-source">
                      <input
                        type="checkbox"
                        checked={members.has(userId)}
                        onChange={() =>
                          setMembers((s) => {
                            const next = new Set(s);
                            if (!next.delete(userId)) next.add(userId);
                            return next;
                          })
                        }
                      />
                      {nameOf(m)}
                    </label>
                  </li>
                );
              })}
            </ul>
          </fieldset>
          {error && (
            <p role="alert" className="hf-form-error">
              {error}
            </p>
          )}
          <div className="hf-form-actions">
            <Button onClick={onClose}>Cancel</Button>
            <Button
              type="submit"
              variant="primary"
              pending={pending}
              disabled={!name.trim()}
            >
              {team ? "Save" : "Create team"}
            </Button>
          </div>
        </form>
      </Dialog>
    </>
  );
}

function TeamsPanel({ data }: { data: AccessData }) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient();
  const [making, setMaking] = useState(false),
    [changing, setChanging] = useState<FoundryTeam>(),
    [editing, setEditing] = useState<FoundryTeam>(),
    [deleting, setDeleting] = useState<FoundryTeam>(),
    [pending, setPending] = useState(false);
  const teams = data.access.data?.teams || [];
  const person = new Map(data.people.map((m) => [m.user?.id || "", nameOf(m)]));
  const remove = async (t: FoundryTeam) => {
    setPending(true);
    try {
      await deleteTeam(id, t.id || "");
      await qc.invalidateQueries({ queryKey: accessQuery(id).queryKey });
      notify(`Deleted ${t.name}.`);
      setDeleting(undefined);
    } catch (e) {
      notify(errorText(e), true);
    } finally {
      setPending(false);
    }
  };
  const principal = (t: FoundryTeam): Principal => ({
    kind: "KIND_TEAM",
    id: t.id || "",
  });
  return (
    <>
      <DirectoryPanel />
      <Panel
        title="Teams"
        subtitle={`Give a team sources once, and every member of it can read what they cover.${teams.some((t) => t.directory) ? " Teams synced from a directory follow its groups." : ""}`}
        actions={
          <Button
            variant="primary"
            size="sm"
            icon={Plus}
            onClick={() => setMaking(true)}
          >
            New team
          </Button>
        }
        padded={false}
      >
        <NoSourcesNudge
          teams={teams}
          grants={[
            ...(data.access.data?.grants || []),
            ...(data.access.data?.subgraphGrants || []),
          ]}
          onSources={setEditing}
        />
        {teams.length ? (
          <ul className="wk-members" aria-label="Teams" data-replay-block>
            {teams.map((t) => {
              const who = (t.memberUserIds || []).map(
                  (u) => person.get(u) || "A former member",
                ),
                // A synced team's name and members are its directory group's.
                provider = syncedFrom(t);
              return (
                <Row
                  key={t.id}
                  icon={<Users size={15} />}
                  title={t.name || "Team"}
                  tags={provider && <Tag>Synced from {provider}</Tag>}
                  lines={`${who.length ? who.join(", ") : "No members"} · ${readsLine(data, principal(t))}`}
                  notes={
                    provider
                      ? [
                          `Members come from ${provider}; change them there.`,
                          leftOutText(
                            (t.directory?.leftOutUserIds || []).map(
                              (u) => person.get(u) || "A former member",
                            ),
                          ),
                        ]
                      : undefined
                  }
                  actions={
                    <>
                      <Button
                        size="sm"
                        data-track="access-sources"
                        aria-label={`Sources for ${t.name}`}
                        onClick={() => setEditing(t)}
                      >
                        Sources
                      </Button>
                      {!provider && (
                        <>
                          <Button
                            size="sm"
                            variant="ghost"
                            aria-label={`Edit ${t.name}`}
                            onClick={() => setChanging(t)}
                          >
                            Edit
                          </Button>
                          <Button
                            size="sm"
                            variant="ghost"
                            aria-label={`Delete ${t.name}`}
                            onClick={() => setDeleting(t)}
                          >
                            Delete
                          </Button>
                        </>
                      )}
                    </>
                  }
                />
              );
            })}
          </ul>
        ) : (
          <EmptyState
            size="sm"
            icon={Users}
            title="No teams yet"
            text="Group members to give them sources together."
          />
        )}
      </Panel>
      {(making || changing) && (
        <TeamDialog
          data={data}
          team={changing}
          onClose={() => {
            setMaking(false);
            setChanging(undefined);
          }}
        />
      )}
      {editing && (
        <GrantsDialog
          data={data}
          principal={principal(editing)}
          name={editing.name || "the team"}
          onClose={() => setEditing(undefined)}
        />
      )}
      {deleting && (
        <ConfirmDialog
          title={`Delete “${deleting.name}”?`}
          description={`Its ${plural(deleting.memberUserIds?.length || 0, "member")} stop reading what it was given. Anyone it restricted stays restricted, reading only what else they hold, until that’s lifted under People.`}
          confirmLabel="Delete team"
          permanent
          tone="danger"
          pending={pending}
          onConfirm={() => remove(deleting)}
          onCancel={() => setDeleting(undefined)}
        />
      )}
    </>
  );
}

// ---------------------------------------------------------------- ontologies

/** Each loaded ontology, and who its current load is shared with: all of it, or part. */
function OntologiesPanel({ data }: { data: AccessData }) {
  const { id } = useWorkspace(),
    keys = useQuery(keysQuery(id));
  const named = new Map<string, string>([
    ...data.people.map(
      (m) =>
        [
          principalKey({ kind: "KIND_USER", id: m.user?.id }),
          nameOf(m),
        ] as const,
    ),
    ...(keys.data || []).map(
      (k) =>
        [
          principalKey({ kind: "KIND_SERVICE_CREDENTIAL", id: k.id }),
          k.name || k.id,
        ] as const,
    ),
    ...(data.access.data?.teams || []).map(
      (t) =>
        [
          principalKey({ kind: "KIND_TEAM", id: t.id }),
          t.name || "A team",
        ] as const,
    ),
  ]);
  const who = (ps: readonly FoundryPrincipal[] = []) =>
    ps.map((p) => named.get(principalKey(p)) || "Someone").join(", ");
  const ontologies = data.access.data?.ontologies || [];
  // Who holds each of its subgraphs, giving anything now or not.
  const bySubgraph = (ontologyId: string) =>
    subgraphHoldersLine(
      data.access.data?.subgraphGrants || [],
      ontologyId,
      (p) => named.get(principalKey(p)) || "Someone",
    );
  return (
    <Panel
      title="Ontologies"
      subtitle="Who each ontology’s current load is shared with, through their own sources. A team’s members read what it is given."
      padded={false}
    >
      {ontologies.length ? (
        <ul className="wk-members" aria-label="Ontologies" data-replay-block>
          {ontologies.map((o) => {
            const name = data.names.ontology(o.ontologyId || "");
            return (
              <li key={o.ontologyId} className="wk-member" aria-label={name}>
                <span className="hf-avatar" aria-hidden>
                  <Shapes size={15} />
                </span>
                <div className="wk-member-text">
                  <strong>{name}</strong>
                  {o.readers?.length ? (
                    <small>Shared with {who(o.readers)}</small>
                  ) : null}
                  {o.partialReaders?.length ? (
                    <small>Part of it: {who(o.partialReaders)}</small>
                  ) : null}
                  {!o.readers?.length && !o.partialReaders?.length && (
                    <small>Not shared with anyone</small>
                  )}
                  {bySubgraph(o.ontologyId || "") && (
                    <small>{bySubgraph(o.ontologyId || "")}</small>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      ) : (
        <EmptyState
          size="sm"
          icon={Shapes}
          title="No ontology is loaded yet"
          text="An ontology shows here once it has a current load."
        />
      )}
    </Panel>
  );
}

// ---------------------------------------------------------------- source permissions

/**
 * The connections whose sources' own permissions narrow their grants: each
 * with what it follows, when its syncs last read who its source shares what
 * with, how many members its people match by email, who isn't matched, its
 * guests, and why its last read failed.
 */
function SourcesPanel({ data }: { data: AccessData }) {
  const { id } = useWorkspace(),
    sources = useQuery(sourcesQuery(id));
  return (
    <Panel
      title="Source permissions"
      subtitle="Connections that follow their source’s own permissions: someone restricted reads only what the source shares with their email, in its documents and its tables alike (a Slack channel’s messages, days and members; its users if Slack knows them and not as a guest). Everyone else reads all of it."
      padded={false}
    >
      {sources.isPending || data.members.isPending ? (
        <div className="wk-pad">
          <SkeletonText lines={2} />
        </div>
      ) : sources.error ? (
        <div className="wk-pad">
          <p role="alert" className="hf-form-error">
            {errorText(sources.error)}
          </p>
          <Button size="sm" onClick={() => void sources.refetch()}>
            Retry
          </Button>
        </div>
      ) : sources.data.length ? (
        <ul
          className="wk-members"
          aria-label="Source permissions"
          data-replay-block
        >
          {sources.data.map((a) => {
            const name = data.names.connection(a.connectorId || ""),
              row = sourcePermissions(
                a,
                (userId) => {
                  const member = data.people.find((m) => m.user?.id === userId);
                  return member ? nameOf(member) : "Unknown user";
                },
                formatRelative,
              );
            return (
              <Row
                key={a.connectorId}
                icon={<SourceLogo source={a.kind || ""} size={15} />}
                title={name}
                tags={
                  <Tag tone={a.stale || a.problem ? "warning" : "neutral"}>
                    {row.follows}
                  </Tag>
                }
                lines={row.line}
                notes={row.notes}
                actions={
                  <ButtonLink
                    size="sm"
                    to={paths.connection(a.connectorId || "")}
                    aria-label={`Open ${name}`}
                  >
                    Open
                  </ButtonLink>
                }
              />
            );
          })}
        </ul>
      ) : (
        <EmptyState
          size="sm"
          icon={ShieldCheck}
          title="No connection follows its source’s permissions"
          text="A Slack connection does: someone restricted reads only the channels they’re in."
        />
      )}
    </Panel>
  );
}

export function AccessTab() {
  const { role } = useWorkspace();
  return canManage(role) ? (
    <AccessTabs />
  ) : (
    <p className="wk-note">Only owners and admins manage who reads what.</p>
  );
}

function AccessTabs() {
  const { id } = useWorkspace();
  const [tab, setTab] = useTabParam(TABS.map((t) => t.id));
  const data = useAccessData(id);
  // A link to a key's sources (paths.keySources) shows Agents and opens
  // them, then leaves the address.
  const [params, setParams] = useSearchParams(),
    opening = keyParam(params.get("principal"));
  const shown = opening ? "agents" : tab;
  return (
    <>
      <Tabs
        label="Access"
        idPrefix="access"
        items={TABS}
        value={shown}
        onChange={setTab}
      />
      <TabPanel
        id={shown}
        value={shown}
        idPrefix="access"
        className="wk-access"
      >
        {data.loading ? (
          <SkeletonText lines={4} />
        ) : data.failed ? (
          <div className="wk-pad">
            <p role="alert" className="hf-form-error">
              Couldn’t load who reads what. {errorText(data.failed)}
            </p>
            <Button size="sm" onClick={data.retry}>
              Retry
            </Button>
          </div>
        ) : shown === "agents" ? (
          <AgentsPanel
            data={data}
            opening={opening}
            onOpened={() =>
              setParams(
                (p) => {
                  const next = new URLSearchParams(p);
                  next.delete("principal");
                  next.delete("tab");
                  return next;
                },
                { replace: true },
              )
            }
          />
        ) : shown === "people" ? (
          <PeoplePanel data={data} />
        ) : shown === "ontologies" ? (
          <OntologiesPanel data={data} />
        ) : tab === "sources" ? (
          <SourcesPanel data={data} />
        ) : (
          <TeamsPanel data={data} />
        )}
      </TabPanel>
    </>
  );
}
