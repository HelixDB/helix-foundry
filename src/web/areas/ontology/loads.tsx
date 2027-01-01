import { useEffect, useMemo, useRef, useState } from "react";
import {
  Link,
  useLocation,
  useNavigate,
  useSearchParams,
} from "react-router-dom";
import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowRight,
  CircleCheck,
  CircleGauge,
  CircleStop,
  DatabaseZap,
  FolderOpen,
  GitCompareArrows,
  ListChecks,
  LoaderCircle,
  MoreHorizontal,
  Play,
  RotateCcw,
  ShieldAlert,
  Trash2,
  TriangleAlert,
  UserSearch,
} from "lucide-react";
import type {
  Connector,
  FoundryLoad,
  GraphJob,
  OntologyVersion,
} from "../../../shared/wfe";
import { LOCAL, SHOWS_COST } from "../../../shared/deployment";
import { ApiError, QUERIES_PAUSED, errorText, sentence } from "../../api";
import {
  Button,
  ButtonLink,
  ConfirmDialog,
  DataGrid,
  Dialog,
  DropdownMenu,
  EmptyState,
  KeyValue,
  MenuItem,
  Page,
  PageHeader,
  Segmented,
  Panel,
  RelativeTime,
  Section,
  SkeletonText,
  SourceLogo,
  StatusBadge,
  connectorLabel,
  formatDate,
  formatNumber,
  formatRelative,
  plural,
  useNow,
  NoValue,
} from "../../kit";
import { paths } from "../../paths";
import { RefreshFailed, canManage, useWorkspace } from "../../ui";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import { connectorsQuery } from "../data/data-api";
import { lastSyncedAt } from "../data/model";
import { needsSignIn } from "../data/sign-ins";
import {
  andList,
  formatBytes,
  formatUsd,
  isTooLarge,
  liveRead,
  tooLargeText,
} from "../documents/model";
import { loadCountsQuery } from "../explore/load-counts";
import { rulesOf } from "../explore/graph-read";
import { startingOf } from "../explore/reads";
import { DatabasePaused } from "../explore/starting";
import { useTenantReads } from "../explore/tenant-reads";
import { SettingsLinked } from "../workspace/ai-gate";
import {
  AllowanceRefusal,
  AllowanceStopped,
  isAllowanceUsed,
} from "../workspace/allowance";
import { stoppedByAllowance } from "../workspace/usage";
import { usePlanEnded } from "../workspace/plan-ended";
import {
  enrichmentLoadText,
  enrichmentQuery,
} from "../workspace/enrichment-api";
import { AskStart } from "./ask-start";
import { versionFormat } from "./format";
import {
  DOCUMENT_BYTES,
  MAX_UPLOADED_DOCUMENTS,
  continueText,
  budgetStopText,
  enrichmentOutcome,
  enrichmentStepText,
  jobBadge,
  kindLabel,
  jobDuration,
  jobTotals,
  loadActions,
  loadBadge,
  loadCoverage,
  loadRefusal,
  loadPaused,
  loadRetry,
  loadDocumentPlan,
  loadDocumentTotals,
  loadRowsLeftOut,
  loadUnreadText,
  loadDocumentsOutcome,
  loadDocumentsText,
  loadSetsLine,
  loadSources,
  ruleEvaluationRefusal,
  scopeNames,
  stagedLoad,
  loadSteps,
  loadVersion,
  lookingUp,
  phaseLabel,
  stoppedWaiting,
  readAgentBundle,
  withLoad,
} from "./model";
import { DataFeed, type FeedItem } from "./ontology-scene";
import { ProgressBar, useHeldJob, useLoadJobProgress } from "./job-progress";
import { Callout } from "./parts";
import {
  cancelLoad,
  continueLoad,
  createLoad,
  deleteLoad,
  isLiveJob,
  ontologyQueries,
  reloadLoad,
  setCurrentLoad,
  setCurrentVersion,
  stopLoadEnrichment,
} from "./queries";
import { cardQueries, useStagedReviewSummary } from "../reviews/cards-api";
import { ChangeList, useComparison } from "./version-changes";
import { dropsDecisions } from "./version-changes-model";
import { UnverifiedWarning, useUnverifiedSubgraphs } from "./make-current";
import { ontologyName, useOntology } from "./scope";
import { useSources, type SourceInfo } from "./sources";
import { useAccessCheck } from "../workspace/access-guard";
import {
  ReloadChecklist,
  SubgraphsSection,
  Ticked,
  useReloadPlan,
} from "./reload";
import {
  needsFullLoad,
  newestReload,
  offersReload,
  reloadButtonText,
  reloadJobText,
} from "./reload-model";
import type { ReloadRequest } from "./reload-param";

// Loading an ontology's database: Load on the current version (an agent
// draft whose status is done), behind a dialog that says what it reads and
// what it may spend; the overview's Data loads section (#loads), every load
// kept, with what it holds and what may be done to it (open, compare, make
// current, cancel one being written, delete); /ontology/:ontologyId/loads/:id, one load, shown like a generation as its data
// feed. Each load writes a full copy of the version beside the others (every
// node and edge carries its id), the newest that finishes becomes current,
// and Foundry keeps five: the current one, one to switch back to and the
// newest others. A staged load (the dialog's Keep serving, or Stage a load
// on a version that isn't current) is written beside the current load and
// never made current by its end: its row says so and how long it has
// waited, opens its review cards read only, and is made current or
// discarded by a person; it is kept outside the five.

// Live times tick every second; finished ones only need minutes.
const tick = (live: boolean) => (live ? 1000 : 30_000);

/** A version's draft and its tables (named), for a load. */
function useLoadPlan(v?: OntologyVersion | null) {
  const { id } = useWorkspace(),
    { id: o } = useOntology();
  const bundle = useMemo(
    () =>
      v && versionFormat(v) === "agent_bundle"
        ? readAgentBundle(v.definition)
        : undefined,
    [v],
  );
  const generation = useQuery({
    ...ontologyQueries.generation(id, o, v?.generationId || ""),
    enabled: !!v?.generationId,
  });
  const sources = useSources(generation.data?.generation?.tables);
  const ids = bundle?.mappings.ok ? loadSources(bundle.mappings.value) : [];
  const tables = ids.map((sourceId) => ({
    sourceId,
    info: sources.byAgentId(sourceId),
  }));
  // The table files its generation drafted from, which its mappings name by
  // document id.
  return { bundle, tables, ids, files: generation.data?.generation?.documents };
}

/** "2 tables from Stripe (customers, invoices)" and the like. */
function tablesText(tables: { sourceId: string; info?: SourceInfo }[]) {
  const byConnector = new Map<string, string[]>();
  for (const t of tables) {
    const key = t.info?.connector || "an unknown source";
    byConnector.set(key, [
      ...(byConnector.get(key) || []),
      t.info?.table || t.sourceId,
    ]);
  }
  return `${plural(tables.length, "table")} from ${[...byConnector]
    .map(([c, names]) => `${c} (${names.join(", ")})`)
    .join(" and ")}`;
}

/**
 * What a load reads of connectors whose account needs signing in again:
 * their tables as their last syncs left them.
 */
function frozenText(frozen: Connector[]) {
  if (!frozen.length) return "";
  if (frozen.length === 1) {
    const c = frozen[0]!,
      at = lastSyncedAt(c);
    return `${c.name || connectorLabel(c.kind)} needs signing in again: its data is frozen as of its last sync${at ? `, ${formatRelative(at)}` : ""}.`;
  }
  return `${andList(frozen.map((c) => c.name || connectorLabel(c.kind)))} need signing in again: their data is frozen as of their last syncs.`;
}

/**
 * Whether a page header offers Load for `version` (its LoadButton shows):
 * for owners and admins, an agent draft whose status is done and whose
 * rules need no evaluation.
 */
export function loadOffered(version: OntologyVersion | null | undefined) {
  if (!version || versionFormat(version) !== "agent_bundle") return false;
  const bundle = readAgentBundle(version.definition);
  return (
    !ruleEvaluationRefusal(version.definition) &&
    !loadRefusal("agent_bundle", bundle.status)
  );
}

/**
 * Load in a page header or callout: for owners and admins, on the current
 * version when it is an agent draft whose status is done. Opens the dialog,
 * at once when `opened`. Where the current load carries its subgraphs, the
 * dialog (not one that only stages) also offers Reload subgraphs: some
 * subgraphs brought up to date in place, or, when the load's
 * `remapVersionId` is this version, the load moved to it in place.
 * `reload`, from `?reload=` or a subgraph row's Reload, opens it there,
 * with that subgraph ticked.
 */
export function LoadButton({
  version,
  size,
  variant = "primary",
  opened = false,
  label = "Load data",
  reload,
}: {
  version: OntologyVersion;
  size?: "sm" | "md";
  variant?: "primary" | "secondary";
  opened?: boolean;
  label?: string;
  reload?: ReloadRequest | null;
}) {
  const { id, role, notify } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    navigate = useNavigate(),
    qc = useQueryClient();
  const loads = useQuery(ontologyQueries.loads(id, o)),
    // The workspace's documents, what the current load read of them, and
    // the sets' names: what a load of this version reads is its scope's.
    documents = useQuery(documentQueries.workspace(id)),
    read = useQuery(documentQueries.list(id, o)),
    sets = useQuery(documentSetQueries.list(id)),
    settings = useQuery(enrichmentQuery(id)),
    connectors = useQuery(connectorsQuery(id));
  const { bundle, tables, ids, files } = useLoadPlan(version);
  // Who would stop reading through source grants, asked before it loads.
  const access = useAccessCheck();
  // The connectors whose tables it reads that are frozen.
  const frozen = (connectors.data?.connectors || []).filter(
    (c) =>
      needsSignIn(c) &&
      tables.some(
        (t) => t.info?.source === "connector" && t.info.connectorId === c.id,
      ),
  );
  const [open, setOpen] = useState(opened),
    [pending, setPending] = useState(false),
    [error, setError] = useState<unknown>(null),
    // One per dialog: a retry after an unclear answer is the same load.
    [token, setToken] = useState(() => (opened ? crypto.randomUUID() : "")),
    // Written beside the current load, which keeps serving until a person
    // makes this one current.
    [keepServing, setKeepServing] = useState(false),
    // Once sent, the token is that choice's: a retry can't change it.
    [sent, setSent] = useState(false),
    // A new load, or some subgraphs of the current one reloaded in place,
    // with the one a row or `?reload=` named ticked.
    [mode, setMode] = useState<"load" | "reload">("load"),
    [ticked, setTicked] = useState<string | undefined>(),
    // How often the dialog opened: each opening starts its ticks afresh.
    [openings, setOpenings] = useState(0);
  const current = loads.data?.loads?.find((l) => l.current),
    waitingStaged = stagedLoad(loads.data?.loads);
  // A version that isn't current is only staged: beside the current load,
  // while no other staged load waits.
  const stageOnly = !version.isCurrent;
  const reloading = offersReload(current, stageOnly) && mode === "reload";
  const plan = useReloadPlan(current, version, bundle, ticked, openings);
  // A row's Reload, or `?reload=`: the dialog opens on Reload subgraphs.
  useEffect(() => {
    if (!reload) return;
    setToken(crypto.randomUUID());
    setSent(false);
    setError(null);
    setMode("reload");
    setTicked(reload.subgraph);
    setOpenings((n) => n + 1);
    setOpen(true);
  }, [reload]);
  if (
    !canManage(role) ||
    !bundle ||
    (stageOnly && (!current || !!waitingStaged))
  )
    return null;
  const staged = stageOnly || (keepServing && !!current && !waitingStaged);
  // A current load of this same version: its version would name either load.
  const sameAsCurrent = current?.versionId === version.id;
  const evaluation = ruleEvaluationRefusal(version.definition);
  if (evaluation) return <p className="on-muted">{evaluation}</p>;
  const refusal = loadRefusal("agent_bundle", bundle.status);
  const live = liveRead(loads.data?.loads);
  if (refusal) return null;
  const scope = version.documentSetIds || [];
  // What the version's routes read: a document of its scope in a set no
  // route names is stored, not read.
  const { total, routed, stored, reading, unreadable, unread, missing } =
    loadDocumentPlan(
      documents.data || [],
      scope,
      bundle.routes.ok ? bundle.routes.value : [],
      // A document the current load failed to read was not read: reading it
      // again is paid for.
      new Set(
        (read.data?.documents || [])
          .filter((d) => d.extraction && d.extraction.status !== "failed")
          .map((d) => d.id),
      ),
      ids,
      documents.data ? files : [],
      // A connector's sets: their documents aren't among the uploads.
      (sets.data || [])
        .filter((s) => s.connector)
        .map((s) => ({
          id: s.id,
          documents: s.documents || 0,
          read: (read.data?.documents || []).filter(
            (d) =>
              d.extraction &&
              d.extraction.status !== "failed" &&
              d.setId === s.id,
          ).length,
        })),
    );
  const scopeText = andList(scopeNames(scope, sets.data || [])),
    // The most a connector's set in scope keeps, if one is.
    kept = Math.max(
      0,
      ...(sets.data || [])
        .filter((s) => s.connector && scope.includes(s.id))
        .map((s) => s.connector?.maxDocuments || 0),
    );
  const enriches = bundle.enrichments.ok && bundle.enrichments.value.length > 0;
  const loadedBefore = !!ontology.currentLoad;
  // A remap moves the load to this version: its `remapVersionId`.
  const remap = current?.remapVersionId === version.id ? version.id : undefined;
  const switchMode = (m: string) => {
    setMode(m === "reload" ? "reload" : "load");
    setToken(crypto.randomUUID());
    setSent(false);
    setError(null);
  };
  const startReload = async () => {
    if (!current) return;
    setPending(true);
    setError(null);
    // A move makes another version the load's: who reads it through grants
    // may read less, or a subgraph grant more, as a load of it would.
    if (
      remap &&
      !(await access.check(
        { loadVersion: { ontologyId: o, versionId: remap } },
        `Move the load to v${version.version}`,
      ))
    )
      return setPending(false);
    setSent(true);
    try {
      await reloadLoad(id, o, current.id, {
        subgraphs: [...plan.selected].sort(),
        clientToken: token,
        ...(remap ? { versionId: remap } : {}),
      });
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      setOpen(false);
      notify(
        remap
          ? `Moving the load to version ${version.version}`
          : `Reloading ${plan.selected.length === 1 ? plan.selected[0] : plural(plan.selected.length, "subgraph")}`,
      );
    } catch (e) {
      setError(e);
    } finally {
      setPending(false);
    }
  };
  const start = async () => {
    setPending(true);
    setError(null);
    if (
      !(await access.check(
        { loadVersion: { ontologyId: o, versionId: version.id } },
        `${staged ? "Stage" : "Load"} v${version.version}`,
      ))
    )
      return setPending(false);
    setSent(true);
    try {
      const { load } = await createLoad(id, o, {
        versionId: version.id,
        clientToken: token,
        ...(staged ? { staged: true } : {}),
      });
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      setOpen(false);
      navigate(paths.load(o, load.id));
    } catch (e) {
      setError(e);
    } finally {
      setPending(false);
    }
  };
  const refused = isAllowanceUsed(error) && <AllowanceRefusal error={error} />;
  return (
    <>
      {live ? (
        <ButtonLink
          size={size}
          variant={variant}
          icon={LoaderCircle}
          to={paths.load(o, live.load.id)}
        >
          Loading…
        </ButtonLink>
      ) : (
        <Button
          size={size}
          variant={variant}
          icon={DatabaseZap}
          onClick={() => {
            setToken(crypto.randomUUID());
            setSent(false);
            setError(null);
            setMode("load");
            setTicked(undefined);
            setOpenings((n) => n + 1);
            setOpen(true);
          }}
        >
          {stageOnly ? "Stage a load" : label}
        </Button>
      )}
      {open && reloading && current && (
        <Dialog
          title={
            remap
              ? `Move the current load to version ${version.version}?`
              : `Reload subgraphs of ${loadVersion(current)}?`
          }
          description={
            remap
              ? `Foundry moves the current load to version ${version.version} in place: it reloads the subgraphs this version changes and reads again the documents their routes read. The other subgraphs stay as loaded, and reads keep going to it.`
              : `Foundry brings the tables the subgraphs you tick read up to their newest data in the current load, in place, then reads the documents it waits for. The other subgraphs stay as loaded, and reads keep going to it.`
          }
          onClose={() => setOpen(false)}
          size="md"
          footer={
            <>
              <Button onClick={() => setOpen(false)}>Cancel</Button>
              <span title={plan.problem || undefined}>
                <Button
                  variant="primary"
                  pending={pending}
                  disabled={
                    !!plan.problem ||
                    (plan.choices.kind !== "same" &&
                      plan.choices.kind !== "remap") ||
                    !!live
                  }
                  onClick={() => void startReload()}
                >
                  {reloadButtonText(plan.selected.length)}
                </Button>
              </span>
            </>
          }
        >
          <div className="on-stack">
            <Segmented
              label="How to load"
              value={mode}
              onChange={switchMode}
              options={[
                { value: "load", label: "New load" },
                { value: "reload", label: "Reload subgraphs" },
              ]}
            />
            <ReloadChecklist
              plan={plan}
              load={current}
              version={version}
              sent={sent}
              sets={sets.data || []}
              onLoadInFull={() => switchMode("load")}
            />
            {plan.problem &&
              (plan.choices.kind === "same" ||
                (plan.choices.kind === "remap" && !plan.choices.refused)) && (
                <p className="on-muted" role="note">
                  <Ticked text={plan.problem} />
                </p>
              )}
            {live && (
              <p className="on-muted" role="note">
                A load or job of this ontology is queued or running; reload once
                it ends.
              </p>
            )}
            {refused ||
              (!!error && (
                <p role="alert" className="hf-form-error">
                  <Ticked text={errorText(error)} />
                </p>
              ))}
          </div>
        </Dialog>
      )}
      {open && !reloading && (
        <Dialog
          title={`${staged ? "Stage" : "Load"} version ${version.version} into ${ontology.databaseName || "the database"}?`}
          description={
            staged && current
              ? `Foundry writes this version into its database beside the current load${sameAsCurrent ? " (a load of this version too)," : `, ${loadVersion(current)},`} which keeps serving reads. Once it finishes, explore it and read its review cards, then make it current or discard it.`
              : loadedBefore
                ? `Foundry writes a new copy of the ontology’s entities and facts into its database, beside the earlier loads, and makes it current once it finishes. Foundry keeps ${RETAINED}: the current one, one to switch back to and the newest others; older ones are deleted in the background.`
                : "Foundry writes the ontology’s entities and facts into its database, beside anything already there. The Explorer reads them from it."
          }
          onClose={() => setOpen(false)}
          size="md"
          footer={
            <>
              <Button onClick={() => setOpen(false)}>Cancel</Button>
              <Button
                variant="primary"
                pending={pending}
                disabled={missing.length > 0}
                onClick={() => void start()}
              >
                {staged ? "Stage" : "Load"}
              </Button>
            </>
          }
        >
          {offersReload(current, stageOnly) && (
            <div className="on-load-mode">
              <Segmented
                label="How to load"
                value={mode}
                onChange={switchMode}
                options={[
                  { value: "load", label: "New load" },
                  { value: "reload", label: "Reload subgraphs" },
                ]}
              />
            </div>
          )}
          <ul className="on-load-plan">
            <li>
              <strong>Tables</strong>
              <span>
                {tables.length
                  ? tablesText(tables)
                  : "None: this version maps no tables."}
                {frozen.length > 0 && ` ${frozenText(frozen)}`}
              </span>
            </li>
            <li>
              <strong>Documents</strong>
              <span>
                {!scope.length
                  ? "None: this version reads no document sets. A generation that picks some reads them."
                  : !sets.data || !documents.data
                    ? sets.error || documents.error
                      ? `Couldn’t read the documents. ${errorText(sets.error || documents.error)}`
                      : "Reading the documents…"
                    : !total
                      ? `None in ${scopeText} yet. Documents you upload there later are read as they arrive.`
                      : loadDocumentsText(
                          { routed, stored, reading, unreadable, unread },
                          scopeText,
                          enriches,
                          loadedBefore
                            ? loads.data?.loads?.find((l) => l.current)
                            : null,
                        )}
              </span>
            </li>
            <li>
              <strong>{SHOWS_COST ? "Spending" : "AI"}</strong>
              <span>
                {SHOWS_COST ? (
                  <>
                    Reading documents runs on your install’s AI model. Foundry
                    sets no monthly limit; one load stops at the cap in your
                    install’s settings
                    {LOCAL && (
                      <>
                        {" "}
                        (<code>FOUNDRY_LOAD_MAX_USD</code>)
                      </>
                    )}
                    . A load that reaches the cap stops, and the documents it
                    didn’t reach wait for the next one.
                  </>
                ) : (
                  "Reading documents uses your plan’s AI. A load that reaches what one may use stops, and the documents it didn’t reach wait for the next one."
                )}
              </span>
            </li>
            <li>
              <strong>Limits</strong>
              <span>
                {MAX_UPLOADED_DOCUMENTS
                  ? `Up to ${formatNumber(MAX_UPLOADED_DOCUMENTS)} uploaded documents`
                  : "Any number of uploaded documents"}
                {kept
                  ? ` and the newest ${formatNumber(kept)} of each connection’s set, of ${formatBytes(DOCUMENT_BYTES)} each.`
                  : ` of ${formatBytes(DOCUMENT_BYTES)} each.`}
              </span>
            </li>
            {enriches && (
              <li>
                <strong>People enrichment</strong>
                <span>
                  {settings.data
                    ? enrichmentLoadText(settings.data)
                    : settings.error
                      ? `Couldn’t read the workspace’s setting. ${errorText(settings.error)}`
                      : "Reading the workspace’s setting…"}
                </span>
              </li>
            )}
          </ul>
          {current && !stageOnly && (
            <label className="checkbox on-load-stage">
              <input
                type="checkbox"
                checked={staged}
                disabled={!!waitingStaged || sent}
                onChange={(e) => setKeepServing(e.target.checked)}
              />
              <span>
                Keep serving{" "}
                {sameAsCurrent ? "the current load" : loadVersion(current)}{" "}
                until I make this one current
                {waitingStaged && (
                  <span className="on-muted">
                    {" "}
                    ({loadVersion(waitingStaged)} is staged already: make it
                    current or discard it first)
                  </span>
                )}
              </span>
            </label>
          )}
          {missing.length > 0 && (
            <p role="alert" className="hf-form-error">
              {andList(missing.map((f) => f.name || "A deleted file"))}, which
              this version maps, {missing.length === 1 ? "was" : "were"} deleted
              or moved out of its sets: a load fails until the version is
              revised to stop mapping {missing.length === 1 ? "it" : "them"}, or
              the file is put back.
            </p>
          )}
          {refused ||
            (!!error && (
              <p role="alert" className="hf-form-error">
                {errorText(error)}
              </p>
            ))}
        </Dialog>
      )}
      {access.dialog}
    </>
  );
}

/** The ontology's queued or running load or extract, if any, as a callout. */
export function LiveLoad() {
  const { id, role } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    // A queued job waits for a card once the workspace's plan has ended.
    planEnded = usePlanEnded(),
    qc = useQueryClient();
  const loads = useQuery(ontologyQueries.loads(id, o));
  const running = liveRead(loads.data?.loads),
    held = useHeldJob(running?.job.id);
  // A job seen live that succeeded stays until its bar has finished.
  const live =
    running ??
    loads.data?.loads
      ?.flatMap((load) => (load.jobs || []).map((job) => ({ load, job })))
      .find(({ job }) => job.id === held.id && job.status === "succeeded");
  const [cancelling, setCancelling] = useState(false);
  const now = useNow(),
    progress = useLoadJobProgress(live?.job);
  // A remap's version, which it moves the load to; and the ontology's
  // current version, whose full load a failed reload may ask for.
  const target = useQuery({
    ...ontologyQueries.version(id, o, live?.job.versionId || ""),
    enabled:
      live?.job.kind === "reload" &&
      !!live.job.versionId &&
      live.job.versionId !== live.load.versionId,
  });
  const currentVersion = useQuery({
    ...ontologyQueries.version(id, o, ontology.currentVersionId || ""),
    enabled: !live && !!ontology.currentVersionId,
  }).data?.version;
  // When it ends, the ontology, its documents and the database's reads change.
  const seen = useRef("");
  useEffect(() => {
    if (running) seen.current = running.job.id;
    else if (seen.current) {
      seen.current = "";
      void qc.invalidateQueries({ queryKey: [id, "ontology", o] });
    }
  }, [running?.job.id, running?.job.status]);
  if (!live) {
    // A staged load that finished waits for a person: its cards to read,
    // then Make current or Discard on the Loads list.
    const staged = stagedLoad(loads.data?.loads),
      current = loads.data?.loads?.find((l) => l.current);
    // A reload the load couldn't take in place, or whose snapshot is gone:
    // only a full load brings its subgraphs up to date.
    const failed = newestReload(current);
    if (
      failed?.status === "failed" &&
      needsFullLoad(failed.error) &&
      (!staged || (staged.status !== "ready" && staged.status !== "partial"))
    )
      return (
        <Callout
          icon={TriangleAlert}
          tone="danger"
          title="The reload needs a full load"
          text={<Ticked text={sentence(failed.error || "")} />}
          action={
            currentVersion?.isCurrent && (
              <LoadButton
                version={currentVersion}
                size="sm"
                variant="secondary"
                label={`Load v${currentVersion.version} in full`}
              />
            )
          }
        />
      );
    if (!staged || (staged.status !== "ready" && staged.status !== "partial"))
      return null;
    return (
      <Callout
        icon={ListChecks}
        title={`${current?.versionId === staged.versionId ? `A new load of ${loadVersion(staged)}` : loadVersion(staged)} is staged, ready to review`}
        text={
          <>
            {current && current.versionId !== staged.versionId
              ? `${loadVersion(current)}, the current load, keeps serving.`
              : "The current load keeps serving."}{" "}
            {canManage(role) ? (
              <>
                Explore it and read its review cards, then make it current or
                discard it from <Link to={paths.loads(o)}>Data loads</Link>.
              </>
            ) : (
              "Explore it and read its review cards; an owner or admin makes it current or discards it."
            )}
          </>
        }
        action={
          <span className="on-card-actions">
            <ButtonLink
              size="sm"
              variant="ghost"
              to={withLoad(paths.explore(o), staged.id)}
            >
              Explore
            </ButtonLink>
            <ButtonLink
              size="sm"
              to={`${paths.review(o)}?load=${encodeURIComponent(staged.id)}`}
            >
              Review cards
            </ButtonLink>
          </span>
        }
      />
    );
  }
  const { job } = live;
  const stagedNow = live.load.origin === "staged" && job.kind === "load";
  // A reload of some subgraphs, in words: "Reloading `billing`".
  const reloadText = reloadJobText(
    job,
    live.load,
    target.data?.version?.version,
  );
  // Owners and admins may stop a load being written; the current one serves.
  const cancel =
    canManage(role) && job.kind === "load" && loadActions(live.load).cancel;
  const actions = (
    <span className="on-card-actions">
      {cancel && (
        <Button size="sm" variant="ghost" onClick={() => setCancelling(true)}>
          {stagedNow ? "Discard" : "Cancel load"}
        </Button>
      )}
      <ButtonLink size="sm" to={paths.load(o, live.load.id)}>
        View progress
      </ButtonLink>
      {cancelling && (
        <CancelLoadDialog
          load={live.load}
          current={loads.data?.loads?.find((l) => l.current)}
          onClose={() => setCancelling(false)}
        />
      )}
    </span>
  );
  const retry = loadRetry(job, ontology.createdAt, now)?.kind,
    starting = retry === "starting",
    indexing = retry === "indexing",
    paused = retry === "paused";
  // Parked while its people are looked up: the tables load next.
  if (lookingUp(job, live.load.enrichment))
    return (
      <Callout
        icon={LoaderCircle}
        live
        title="Loading the database: looking up people"
        text={`${enrichmentStepText(live.load.enrichment!)}. Tables load next.`}
        action={actions}
      />
    );
  const work =
    job.kind === "extract"
      ? "The reading"
      : job.kind === "resend"
        ? "Applying the decisions"
        : job.kind === "reload"
          ? "The reload"
          : "The load";
  return (
    <Callout
      icon={LoaderCircle}
      live
      title={
        paused ? (
          "Queries on this database are paused"
        ) : starting ? (
          job.kind === "extract" ? (
            "New documents are waiting for the new database"
          ) : job.kind === "resend" ? (
            "Decisions are waiting for the new database"
          ) : (
            "A load is waiting for the new database"
          )
        ) : indexing ? (
          job.kind === "extract" ? (
            "New documents are waiting for the database’s indexes"
          ) : job.kind === "resend" ? (
            "Decisions are waiting for the database’s indexes"
          ) : (
            "A load is waiting for the database’s indexes"
          )
        ) : planEnded && job.status === "queued" ? (
          `${work} is waiting. It starts when a card is added`
        ) : reloadText ? (
          job.status === "queued" ? (
            <Ticked text={`${reloadText}: queued`} />
          ) : (
            <Ticked text={`${reloadText}: ${phaseLabel(job).toLowerCase()}`} />
          )
        ) : job.status === "queued" ? (
          job.kind === "extract" ? (
            "New documents are queued for reading"
          ) : job.kind === "resend" ? (
            "Decisions are queued for this load"
          ) : job.kind === "apply" ? (
            "Changed tables are queued for this load"
          ) : stagedNow ? (
            `Staging ${loadVersion(live.load)} is queued`
          ) : (
            "A load is queued"
          )
        ) : job.kind === "extract" ? (
          `Reading new documents into ${loadVersion(live.load)}`
        ) : job.kind === "resend" ? (
          `Applying decisions to ${loadVersion(live.load)}`
        ) : job.kind === "apply" ? (
          `Updating ${loadVersion(live.load)}’s changed tables: ${phaseLabel(job).toLowerCase()}`
        ) : stagedNow ? (
          `Staging ${loadVersion(live.load)}: ${phaseLabel(job).toLowerCase()}`
        ) : (
          `Loading the database: ${phaseLabel(job).toLowerCase()}`
        )
      }
      text={
        paused
          ? `${work} tries again a few times, then stops. Contact Helix to turn queries back on.`
          : starting
            ? `Your new database is starting. ${work} tries again automatically once it’s ready.`
            : indexing
              ? `Helix builds the database’s indexes before it writes. ${work} carries on by itself once they’re ready.`
              : job.kind === "resend"
                ? "Approved claims are written from their documents’ saved readings, and chosen values are sent, at no model cost."
                : job.kind === "reload"
                  ? "Their tables are brought up to their newest data in place, then the documents waiting are read; the other subgraphs stay as loaded, and reads keep going to this load."
                  : stagedNow
                    ? "It is written beside the current load, which keeps serving until you make this one current."
                    : "What it writes shows in the Explorer as it goes."
      }
      action={actions}
    >
      {progress && !starting && !indexing && !paused && (
        <ProgressBar
          progress={progress}
          id={job.id}
          label={`Progress of ${ontologyName(ontology)}’s load`}
          onFinished={held.finish}
        />
      )}
    </Callout>
  );
}

/**
 * Confirms cancelling a load being written: its job stops and what it wrote
 * is deleted in the background, while the current load keeps serving.
 */
function CancelLoadDialog({
  load,
  current,
  onClose,
}: {
  load: FoundryLoad;
  current: FoundryLoad | undefined;
  onClose: () => void;
}) {
  const { id, notify } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient();
  const [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  return (
    <ConfirmDialog
      title={
        load.origin === "staged"
          ? `Discard the staged ${loadVersion(load)}?`
          : `Cancel ${loadVersion(load)} from ${formatDate(load.createdAt, false)}?`
      }
      description={`Foundry stops this load and deletes the partial data it wrote from the database, in the background. ${!current ? "No load is current yet, so there is nothing to read until the next load." : current.versionId === load.versionId ? "The current load keeps serving reads." : `${loadVersion(current)}, the current load, keeps serving reads.`} The schema version stays as it is.`}
      confirmLabel={load.origin === "staged" ? "Discard load" : "Cancel load"}
      cancelLabel="Keep loading"
      tone="danger"
      pending={busy}
      onConfirm={async () => {
        setBusy(true);
        setError("");
        try {
          await cancelLoad(id, o, load.id);
          notify(
            `${load.origin === "staged" ? "Discarded" : "Cancelled"} ${loadVersion(load)}`,
          );
          await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
          onClose();
        } catch (e) {
          setError(errorText(e));
        } finally {
          setBusy(false);
        }
      }}
      onCancel={onClose}
    >
      {error && (
        <p role="alert" className="hf-form-error">
          {error}
        </p>
      )}
    </ConfirmDialog>
  );
}

/**
 * Confirms continuing a load that failed or stopped at its budget, in the
 * same load (continueText). Its end may make its version what grantees read,
 * so a failed one is checked as a load of its version is.
 */
function ContinueLoadDialog({
  load,
  onClose,
}: {
  load: FoundryLoad;
  onClose: () => void;
}) {
  const { id, notify } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient();
  const access = useAccessCheck();
  const [token] = useState(() => crypto.randomUUID()),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const run = async () => {
    setBusy(true);
    setError("");
    try {
      if (
        load.status === "failed" &&
        !(await access.check(
          { loadVersion: { ontologyId: o, versionId: load.versionId || "" } },
          `Continue ${loadVersion(load)}`,
        ))
      )
        return;
      await continueLoad(id, o, load, token);
      notify(`Continuing ${loadVersion(load)}`);
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      onClose();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <ConfirmDialog
        title={`Continue ${loadVersion(load)} from ${formatDate(load.createdAt, false)}?`}
        description={continueText(load)}
        confirmLabel="Continue"
        pending={busy}
        onConfirm={run}
        onCancel={onClose}
      >
        {error && (
          <p role="alert" className="hf-form-error">
            {error}
          </p>
        )}
      </ConfirmDialog>
      {access.dialog}
    </>
  );
}

/** Continue on a load's page, for owners and admins, where it is offered. */
function ContinueButton({
  load,
  size = "sm",
}: {
  load: FoundryLoad;
  size?: "sm" | "md";
}) {
  const { role } = useWorkspace();
  const [open, setOpen] = useState(false);
  if (!canManage(role) || !loadActions(load).resume) return null;
  return (
    <>
      <Button size={size} icon={Play} onClick={() => setOpen(true)}>
        Continue
      </Button>
      {open && (
        <ContinueLoadDialog load={load} onClose={() => setOpen(false)} />
      )}
    </>
  );
}

/** On an ontology's overview: the current version isn't loaded yet. */
export function NotLoaded({ version }: { version: OntologyVersion }) {
  const { id, role } = useWorkspace(),
    { id: o } = useOntology();
  const loads = useQuery(ontologyQueries.loads(id, o));
  const bundle = useMemo(
    () =>
      versionFormat(version) === "agent_bundle"
        ? readAgentBundle(version.definition)
        : undefined,
    [version],
  );
  const list = loads.data?.loads || [];
  if (!loads.isSuccess || liveRead(list) || !bundle) return null;
  if (loadRefusal("agent_bundle", bundle.status)) return null;
  const evaluation = ruleEvaluationRefusal(version.definition);
  if (evaluation)
    return (
      <Callout
        icon={DatabaseZap}
        tone="muted"
        title="Rules need evaluation"
        text={evaluation}
      />
    );
  const finished = (l: FoundryLoad) =>
    l.status === "ready" || l.status === "partial";
  if (list.some((l) => l.versionId === version.id && finished(l))) return null;
  const other = list.some(finished);
  return (
    <Callout
      icon={DatabaseZap}
      tone="muted"
      title={
        other
          ? `No load holds version ${version.version} yet`
          : `Version ${version.version} isn’t loaded yet`
      }
      text={
        canManage(role)
          ? "Load it to write its tables and your documents into the database."
          : "An owner or admin can load it to write its tables and your documents into the database."
      }
      action={<LoadButton version={version} size="sm" variant="secondary" />}
    />
  );
}

// How many loads Foundry keeps: the current one, one to roll back to and the
// newest others (foundry.graph.retain_loads).
const RETAINED = 5;

/**
 * What a load holds, from bitmap counts in the database: its version's
 * types (nodes) and links (facts). Read in the background, through the
 * database's shared limiter.
 */
function useLoadCounts(load: FoundryLoad, version?: OntologyVersion | null) {
  const { id: ws } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    { readLater } = useTenantReads();
  const query = loadCountsQuery(ws, o, readLater, load, version);
  return useQuery({
    ...query,
    enabled: query.enabled && !!ontology.tenantId,
    select: (counts) => {
      const sum = (m: Map<string, number | null>) =>
        [...m.values()].reduce<number | null>(
          (total, n) => (total === null || n === null ? null : total + n),
          0,
        );
      return { nodes: sum(counts.nodes), facts: sum(counts.edges) };
    },
  });
}

function CountCell({
  load,
  version,
  what,
}: {
  load: FoundryLoad;
  version?: OntologyVersion | null;
  what: "nodes" | "facts";
}) {
  const counts = useLoadCounts(load, version);
  const n = counts.data?.[what];
  if (load.status === "deleting" || load.status === "delete_failed")
    return <NoValue />;
  if (startingOf(counts.error ?? counts.failureReason))
    return (
      <span
        className="on-muted"
        title="Your new database is starting. The page updates automatically."
      >
        …
      </span>
    );
  if (counts.error)
    return (
      <span className="on-muted" title={errorText(counts.error)}>
        ?
      </span>
    );
  return n === undefined || n === null ? (
    <span className="on-muted">…</span>
  ) : (
    <>{n.toLocaleString()}</>
  );
}

/**
 * A load's jobs in a line: the newest, with its progress or result (or that
 * it waits for its new database to start, or for the database's indexes:
 * loadRetry) and what it spent.
 */
function jobsText(
  l: FoundryLoad,
  ontologyCreatedAt: string | null | undefined,
  now: number,
) {
  const jobs = l.jobs || [];
  const live = jobs.find(isLiveJob),
    shown = live || jobs[0];
  if (!shown) return "";
  const p = shown.progress || {};
  const total = jobTotals(l);
  const retry = loadRetry(shown, ontologyCreatedAt, now)?.kind;
  // A live reload in words ("Reloading billing"), an ended one by its kind.
  const reloading =
    shown.kind === "reload" && isLiveJob(shown)
      ? reloadJobText(shown, l)?.replace(/`/g, "")
      : undefined;
  const step =
    reloading && !retry
      ? `${reloading}: ${phaseLabel(shown).toLowerCase()}${p.documentsTotal ? ` ${p.documentsDone || 0}/${p.documentsTotal}` : ""}`
      : retry === "paused"
        ? `${kindLabel(shown)}: queries paused`
        : retry === "starting"
          ? `${kindLabel(shown)}: database starting`
          : retry === "indexing"
            ? `${kindLabel(shown)}: building indexes`
            : lookingUp(shown, l.enrichment)
              ? `${kindLabel(shown)}: looking up people`
              : isLiveJob(shown)
                ? `${kindLabel(shown)}: ${phaseLabel(shown).toLowerCase()}${p.documentsTotal ? ` ${p.documentsDone || 0}/${p.documentsTotal}` : ""}`
                : `${kindLabel(shown)}: ${jobBadge(shown).label.toLowerCase()}`;
  return [
    step,
    plural(total.count, "job"),
    SHOWS_COST && formatUsd(total.usdMicros),
  ]
    .filter(Boolean)
    .join(" · ");
}

/** Kept, or on its way out: what retention says of a load. */
/**
 * Make current for the staged load, from the Loads list or its Review page:
 * the access check, then the load; then, ticked while the load's version
 * isn't current, its version, checked as the version page's Make current
 * checks one (`useComparison`): what it lacks of the current version, and
 * whether making it current deletes review decisions about them
 * (`dropsDecisions`), held until that is known. A load made current stays
 * so if the version's change then fails: the dialog closes saying so.
 */
export function PromoteStagedDialog({
  load,
  onClose,
}: {
  load: FoundryLoad;
  onClose: () => void;
}) {
  const { id, notify } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    qc = useQueryClient();
  const loads = useQuery(ontologyQueries.loads(id, o)),
    currentLoad = loads.data?.loads?.find((l) => l.current);
  const versionId = load.versionId || "",
    currentVersionId = ontology.currentVersionId || "",
    otherVersion = !!versionId && versionId !== currentVersionId;
  const [withVersion, setWithVersion] = useState(otherVersion),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const access = useAccessCheck();
  // The load's version whole (the comparison reads the same query), for
  // its format and number.
  const version = useQuery({
    ...ontologyQueries.version(id, o, versionId),
    enabled: otherVersion,
  }).data?.version;
  const comparison = useComparison(
    version ?? ({ id: versionId } as OntologyVersion),
    currentVersionId,
    otherVersion && withVersion,
  );
  // Making its version current warns of the version's unverified subgraphs.
  const unverified = useUnverifiedSubgraphs(
    versionId,
    otherVersion && withVersion,
  );
  const removed =
    comparison.state === "ready" ? comparison.changes.removed : [];
  const v = loadVersion(load);
  const run = async () => {
    setBusy(true);
    setError("");
    if (
      !(await access.check(
        { loadVersion: { ontologyId: o, versionId } },
        `Make ${v} current`,
      ))
    ) {
      setBusy(false);
      return;
    }
    try {
      await setCurrentLoad(id, o, load.id, true);
    } catch (e) {
      setError(errorText(e));
      setBusy(false);
      return;
    }
    void qc.invalidateQueries({ queryKey: cardQueries.summary(id).queryKey });
    if (withVersion && otherVersion) {
      try {
        await setCurrentVersion(id, o, {
          versionId,
          expectedCurrentVersionId: currentVersionId,
        });
        notify(`${v} is the current load and version`);
      } catch (e) {
        notify(
          `${v} is the current load, but its version couldn’t be made current: ${errorText(e)} Make it current from the version’s page.`,
          e,
        );
      }
    } else notify(`${v} is the current load`);
    await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
    setBusy(false);
    onClose();
  };
  return (
    <>
      <ConfirmDialog
        title={`Make the staged ${v} current?`}
        description={`The Explorer, Records, Founder and review cards read it from then on${currentLoad ? `, and ${loadVersion(currentLoad)} stays as the load to switch back to` : ""}. Nothing is written or deleted.`}
        // Unchecked, or lacking what the current version defines, it says
        // so in the danger tone.
        confirmLabel={
          comparison.state === "failed"
            ? "Make current without checking"
            : removed.length
              ? `Make current without ${removed.length === 1 ? "it" : "them"}`
              : "Make current"
        }
        tone={
          comparison.state === "failed" || removed.length ? "danger" : "default"
        }
        pending={busy || comparison.state === "loading"}
        onConfirm={run}
        onCancel={onClose}
      >
        {otherVersion && (
          <label className="checkbox on-load-stage">
            <input
              type="checkbox"
              checked={withVersion}
              onChange={(e) => setWithVersion(e.target.checked)}
            />
            <span>
              Also make {v} the current version, so new loads write it
            </span>
          </label>
        )}
        {comparison.state === "loading" && (
          <p className="on-muted" role="status">
            Checking what it changes from the current version…
          </p>
        )}
        {comparison.state === "failed" && (
          <p className="on-muted" role="status">
            Couldn’t read the versions to check what {v} lacks of the current
            one, which new loads would stop writing.{" "}
            <button
              type="button"
              className="on-link"
              onClick={comparison.retry}
            >
              Check again
            </button>
          </p>
        )}
        {removed.length > 0 && (
          <>
            <p>
              {v} lacks{" "}
              {removed.length === 1
                ? "one thing"
                : `${formatNumber(removed.length)} things`}{" "}
              the current version defines, which new loads stop writing.{" "}
              {version && dropsDecisions(versionFormat(version), removed)
                ? "Review decisions about the types and properties it lacks are deleted, and making the current version current again doesn’t bring them back."
                : "You can switch back at any time."}
            </p>
            <div className="on-changes-removed">
              <ChangeList items={removed} removed />
            </div>
          </>
        )}
        {otherVersion && withVersion && (
          <UnverifiedWarning unverified={unverified} />
        )}
        {error && (
          <p role="alert" className="hf-form-error">
            {error}
          </p>
        )}
      </ConfirmDialog>
      {access.dialog}
    </>
  );
}

const retentionText = (l: FoundryLoad) =>
  l.status === "deleting"
    ? "Deleting"
    : l.status === "delete_failed"
      ? "Delete failed"
      : "Kept";

type Pending =
  | { kind: "delete"; load: FoundryLoad }
  | { kind: "retry"; load: FoundryLoad }
  | { kind: "cancel"; load: FoundryLoad }
  | { kind: "continue"; load: FoundryLoad }
  | { kind: "promote"; load: FoundryLoad };

export function LoadsSection({
  placed,
}: {
  // What stands above it is in, so where it is is where it stays.
  placed: boolean;
}) {
  const { id, role, notify } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    navigate = useNavigate(),
    [, setParams] = useSearchParams(),
    qc = useQueryClient();
  const loads = useQuery(ontologyQueries.loads(id, o));
  const rows = loads.data?.loads || [];
  const versionIds = [
    ...new Set(rows.flatMap((l) => (l.versionId ? [l.versionId] : []))),
  ];
  // Below the schema, out of sight of most visits: what costs reads for
  // each load (its version, whole, and its counts from the ontology's
  // database) waits until the section, in its place, comes near the screen.
  // A link to it asks for them itself: what arrives above it later may push
  // it off the screen it was scrolled to.
  const section = useRef<HTMLDivElement>(null),
    shown = !!loads.data?.loads?.length,
    linked = useLocation().hash === "#loads",
    [near, setNear] = useState(
      () => linked || typeof IntersectionObserver === "undefined",
    );
  useEffect(() => {
    const el = section.current;
    if (near) return;
    if (linked) return setNear(true);
    if (!placed || !el) return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) setNear(true);
      },
      { rootMargin: "200px" },
    );
    observer.observe(el);
    return () => observer.disconnect();
  }, [near, linked, placed, shown]);
  const versions = useQueries({
    queries: versionIds.map((v) => ({
      ...ontologyQueries.version(id, o, v),
      enabled: near,
    })),
  });
  const versionOf = (l: FoundryLoad) =>
    versions[versionIds.indexOf(l.versionId || "")]?.data?.version;
  const now = useNow(tick(rows.some((l) => l.jobs?.some(isLiveJob))));
  const [pending, setPending] = useState<Pending | null>(null),
    [busy, setBusy] = useState(""),
    [error, setError] = useState("");
  const currentLoad = rows.find((l) => l.current),
    staged = stagedLoad(rows),
    stagedOpen = useStagedReviewSummary().get(o);
  const manage = canManage(role);
  // The current load's subgraphs, ordered as its version lays them out,
  // and the ontology's current version, which a reload may move it to.
  const currentVersion = useQuery({
    ...ontologyQueries.version(id, o, ontology.currentVersionId || ""),
    enabled:
      near && !!currentLoad?.subgraphs?.length && !!ontology.currentVersionId,
  }).data?.version;
  const loadVersionOf = currentLoad ? versionOf(currentLoad) : undefined;
  const layout = useMemo(
    () =>
      loadVersionOf && versionFormat(loadVersionOf) === "agent_bundle"
        ? readAgentBundle(loadVersionOf.definition).layout
        : undefined,
    [loadVersionOf],
  );
  const access = useAccessCheck();
  const act = async (
    l: FoundryLoad,
    run: () => Promise<unknown>,
    done: string,
  ) => {
    setBusy(l.id);
    setError("");
    try {
      await run();
      notify(done);
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      setPending(null);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy("");
    }
  };
  const explore = (l: FoundryLoad, compareWith?: FoundryLoad) =>
    withLoad(paths.explore(o), l.current ? null : l.id) +
    (compareWith
      ? `${l.current ? "?" : "&"}compare=${encodeURIComponent(compareWith.id)}`
      : "");
  const failed = !loads.data && !!loads.error;
  if (!failed && !rows.length) return null;
  return (
    <div id="loads" ref={section}>
      <Section
        id="on-loads"
        title="Data loads"
        description={`Each one writes your tables, as a schema version maps them, then your documents, into ${ontology.databaseName || "the ontology’s database"}, beside the others. Reads go to the current one. Foundry keeps ${RETAINED}: the current one, one to switch back to and the newest others; older ones are deleted from the database in the background.`}
      >
        {loads.data && <RefreshFailed query={loads} />}
        {access.dialog}
        {failed ? (
          <EmptyState
            icon={DatabaseZap}
            title="Couldn’t load the loads"
            text={errorText(loads.error)}
            action={<Button onClick={() => void loads.refetch()}>Retry</Button>}
          />
        ) : (
          <>
            {error && !pending && (
              <p role="alert" className="hf-form-error">
                {error}
              </p>
            )}
            <DataGrid<FoundryLoad & { statusText: string }>
              label="Loads"
              loading={loads.isPending}
              rows={rows.map((l) => ({ ...l, statusText: l.status || "" }))}
              getRowKey={(l) => l.id}
              rowHeight={48}
              maxHeight={640}
              onRowClick={(l) => navigate(paths.load(o, l.id))}
              typeIcons={false}
              columns={[
                {
                  key: "version",
                  label: "Version",
                  // Room for a staged load's badge, open cards and age.
                  width: staged ? 330 : 120,
                  sortValue: (l) => Number(loadVersion(l).slice(1)) || 0,
                  render: (l) => (
                    <span className="on-load-version">
                      <Link to={paths.load(o, l.id)} className="on-row-link">
                        {loadVersion(l)}
                      </Link>
                      {l.current && (
                        <StatusBadge
                          status="healthy"
                          label="Current"
                          size="sm"
                        />
                      )}
                      {l.id === staged?.id && (
                        <StatusBadge status="review" label="Staged" size="sm" />
                      )}
                      {l.id === staged?.id && (
                        <span
                          className="on-muted on-load-staged"
                          title={`Staged ${formatDate(l.createdAt)}`}
                        >
                          {stagedOpen?.loadId === l.id &&
                          !stagedOpen.indexing &&
                          stagedOpen.open !== undefined
                            ? `${formatNumber(stagedOpen.open)}${stagedOpen.more ? "+" : ""} to review · `
                            : ""}
                          <RelativeTime
                            value={l.createdAt || ""}
                            prefix="staged "
                          />
                        </span>
                      )}
                    </span>
                  ),
                },
                {
                  key: "statusText",
                  label: "Status",
                  width: 110,
                  render: (l) => {
                    const b = loadBadge(l);
                    return (
                      <StatusBadge
                        status={b.status}
                        label={b.label}
                        size="sm"
                      />
                    );
                  },
                },
                {
                  key: "createdAt",
                  label: "Created",
                  width: 100,
                  type: "timestamp",
                  render: (l) => <RelativeTime value={l.createdAt || ""} />,
                },
                {
                  key: "finishedAt",
                  label: "Finished",
                  width: 100,
                  hideBelow: 860,
                  type: "timestamp",
                  render: (l) =>
                    l.finishedAt ? (
                      <RelativeTime value={l.finishedAt} />
                    ) : (
                      <NoValue />
                    ),
                },
                {
                  key: "nodes",
                  label: "Nodes",
                  width: 80,
                  type: "integer",
                  sortable: false,
                  render: (l) => (
                    <CountCell
                      load={l}
                      // One in the cache already would count at once.
                      version={near ? versionOf(l) : undefined}
                      what="nodes"
                    />
                  ),
                },
                {
                  key: "facts",
                  label: "Facts",
                  width: 80,
                  type: "integer",
                  sortable: false,
                  render: (l) => (
                    <CountCell
                      load={l}
                      version={near ? versionOf(l) : undefined}
                      what="facts"
                    />
                  ),
                },
                {
                  key: "jobs",
                  label: "Jobs",
                  width: 210,
                  grow: true,
                  sortable: false,
                  render: (l) =>
                    jobsText(l, ontology.createdAt, now) || <NoValue />,
                },
                {
                  key: "retention",
                  label: "Retention",
                  width: 100,
                  hideBelow: 760,
                  sortValue: retentionText,
                  render: retentionText,
                },
                {
                  key: "actions",
                  label: <span className="hf-sr-only">Actions</span>,
                  className: "on-actions",
                  width: 110,
                  sortable: false,
                  render: (l) => {
                    // Open, then a menu of what else applies to the row.
                    const can = loadActions(l),
                      gone =
                        l.status === "deleting" || l.status === "delete_failed",
                      compare =
                        !!currentLoad &&
                        !l.current &&
                        l.status !== "writing" &&
                        !gone,
                      setCurrent = manage && can.setCurrent,
                      remove = manage && can.remove,
                      retry = manage && can.retryDelete,
                      cancel = manage && can.cancel,
                      resume = manage && can.resume,
                      // A staged load waiting: its cards are read only,
                      // and Delete discards it.
                      isStaged = l.id === staged?.id,
                      review =
                        isStaged &&
                        (l.status === "ready" || l.status === "partial");
                    return (
                      <span className="on-row-actions">
                        {!gone && (
                          <ButtonLink size="sm" variant="ghost" to={explore(l)}>
                            Open
                          </ButtonLink>
                        )}
                        {(compare ||
                          review ||
                          setCurrent ||
                          remove ||
                          retry ||
                          resume ||
                          cancel) && (
                          <DropdownMenu
                            label={`More actions for ${loadVersion(l)}`}
                            align="end"
                            triggerClassName="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon"
                            trigger={
                              busy === l.id ? (
                                <LoaderCircle
                                  size={14}
                                  className="hf-spin"
                                  aria-hidden
                                />
                              ) : (
                                <MoreHorizontal size={14} aria-hidden />
                              )
                            }
                          >
                            {resume && (
                              <MenuItem
                                icon={Play}
                                onSelect={() =>
                                  setPending({ kind: "continue", load: l })
                                }
                              >
                                Continue
                              </MenuItem>
                            )}
                            {compare && (
                              <MenuItem
                                icon={GitCompareArrows}
                                to={explore(l, currentLoad)}
                              >
                                Compare with current
                              </MenuItem>
                            )}
                            {review && (
                              <MenuItem
                                icon={ListChecks}
                                to={`${paths.review(o)}?load=${encodeURIComponent(l.id)}`}
                              >
                                Review cards
                              </MenuItem>
                            )}
                            {setCurrent && isStaged && (
                              <MenuItem
                                icon={CircleCheck}
                                disabled={busy === l.id}
                                onSelect={() =>
                                  setPending({ kind: "promote", load: l })
                                }
                              >
                                Make current
                              </MenuItem>
                            )}
                            {setCurrent && !isStaged && (
                              <MenuItem
                                icon={CircleCheck}
                                disabled={busy === l.id}
                                onSelect={() =>
                                  void access
                                    .check(
                                      {
                                        loadVersion: {
                                          ontologyId: o,
                                          versionId: l.versionId || "",
                                        },
                                      },
                                      `Set ${loadVersion(l)} current`,
                                    )
                                    .then((go) => {
                                      if (!go) return;
                                      void act(
                                        l,
                                        () => setCurrentLoad(id, o, l.id),
                                        `${loadVersion(l)} is the current load`,
                                      );
                                    })
                                }
                              >
                                Set current
                              </MenuItem>
                            )}
                            {cancel && (
                              <MenuItem
                                icon={CircleStop}
                                danger
                                onSelect={() => {
                                  setError("");
                                  setPending({ kind: "cancel", load: l });
                                }}
                              >
                                {isStaged ? "Discard" : "Cancel load"}
                              </MenuItem>
                            )}
                            {remove && (
                              <MenuItem
                                icon={Trash2}
                                danger
                                onSelect={() => {
                                  setError("");
                                  setPending({ kind: "delete", load: l });
                                }}
                              >
                                {isStaged ? "Discard" : "Delete"}
                              </MenuItem>
                            )}
                            {retry && (
                              <MenuItem
                                icon={RotateCcw}
                                disabled={busy === l.id}
                                onSelect={() =>
                                  void act(
                                    l,
                                    () => deleteLoad(id, o, l.id),
                                    `Deleting ${loadVersion(l)} again`,
                                  )
                                }
                              >
                                Retry delete
                              </MenuItem>
                            )}
                          </DropdownMenu>
                        )}
                      </span>
                    );
                  },
                },
              ]}
            />
          </>
        )}
      </Section>
      {currentLoad?.subgraphs?.length ? (
        <SubgraphsSection
          load={currentLoad}
          loads={rows}
          layout={layout ?? { kind: "whole" }}
          currentVersion={currentVersion}
          offersLoad={loadOffered(currentVersion)}
          // A row's Reload opens the header's Load dialog on Reload
          // subgraphs (`?reload=`), where the mode and version are decided.
          {...(manage && {
            onReload: (name: string) =>
              setParams((p) => {
                const next = new URLSearchParams(p);
                next.set("reload", name);
                return next;
              }),
          })}
        />
      ) : null}
      {pending?.kind === "cancel" && (
        <CancelLoadDialog
          load={pending.load}
          current={currentLoad}
          onClose={() => setPending(null)}
        />
      )}
      {pending?.kind === "continue" && (
        <ContinueLoadDialog
          load={pending.load}
          onClose={() => setPending(null)}
        />
      )}
      {pending?.kind === "promote" && (
        <PromoteStagedDialog
          load={pending.load}
          onClose={() => setPending(null)}
        />
      )}
      {pending?.kind === "delete" && (
        <ConfirmDialog
          title={
            pending.load.id === staged?.id
              ? `Discard the staged ${loadVersion(pending.load)}?`
              : `Delete ${loadVersion(pending.load)} from ${formatDate(pending.load.createdAt, false)}?`
          }
          description={
            pending.load.id === staged?.id
              ? `Foundry deletes everything this staged load wrote from the database, in the background.${!currentLoad ? "" : currentLoad.versionId === pending.load.versionId ? " The current load keeps serving." : ` ${loadVersion(currentLoad)}, the current load, keeps serving.`} The schema version stays as it is.`
              : "Foundry deletes everything this load wrote from the database, in the background. Edges you added to this load’s nodes are deleted with them. Your own data and the other loads stay."
          }
          confirmLabel={
            pending.load.id === staged?.id ? "Discard load" : "Delete load"
          }
          tone="danger"
          pending={busy === pending.load.id}
          onConfirm={() =>
            act(
              pending.load,
              () => deleteLoad(id, o, pending.load.id),
              `Deleting ${loadVersion(pending.load)}`,
            )
          }
          onCancel={() => setPending(null)}
        >
          {error && (
            <p role="alert" className="hf-form-error">
              {error}
            </p>
          )}
        </ConfirmDialog>
      )}
    </div>
  );
}

/** Which days a load covers of each of its tables, and where rows are missing. */
function DatesCovered({ load }: { load: FoundryLoad }) {
  const rows = loadCoverage(load);
  if (!rows.length) return null;
  return (
    <Panel
      title="Dates covered"
      subtitle="The days Helix asked each source for. A source may still be adding to the last few."
    >
      <DataGrid<(typeof rows)[number]>
        label="Dates covered"
        rows={rows}
        getRowKey={(r) => r.key}
        rowHeight={40}
        typeIcons={false}
        columns={[
          {
            key: "table",
            label: "Table",
            width: 280,
            sortValue: (r) => `${r.connector} ${r.table}`,
            render: (r) => (
              <span
                className="on-cell-text"
                title={`${r.connector} · ${r.table}`}
              >
                <SourceLogo source={r.kind} size={14} /> {r.connector} ·{" "}
                {r.table}
              </span>
            ),
          },
          {
            key: "days",
            label: "Dates",
            width: 240,
            sortable: false,
            render: (r) =>
              r.days || <span className="on-muted">Not known</span>,
          },
          {
            key: "short",
            label: "Rows missing",
            width: 320,
            sortable: false,
            render: (r) =>
              r.short ? (
                <span className="on-error-text on-cell-text" title={r.short}>
                  {r.short}
                </span>
              ) : (
                <NoValue />
              ),
          },
        ]}
      />
    </Panel>
  );
}

export function LoadPage({ loadId }: { loadId: string }) {
  const { id, role, notify } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    navigate = useNavigate(),
    qc = useQueryClient();
  const [stopping, setStopping] = useState(false),
    // A question asked from the page's suggestions, answered on it.
    [asked, setAsked] = useState<string | null>(null);
  const query = useQuery(ontologyQueries.load(id, o, loadId));
  const l = query.data?.load;
  // The job the page shows: the live one, else the newest that wrote or read.
  const j =
    l?.jobs?.find(isLiveJob) || l?.jobs?.find((x) => x.kind !== "delete");
  const documents = useQuery(documentQueries.list(id, o));
  // The sets' names, for those the load's version doesn't read: read only
  // when it has such documents. A grantee's load counts none, and a grantee
  // may not list the sets.
  const sets = useQuery({
    ...documentSetQueries.list(id),
    enabled: !!l?.documentSets?.some((s) => (s.notRead || 0) > 0),
  });
  // A job this page saw running keeps its bar once it succeeds, so the bar
  // finishes before it fades.
  const ran = useRef("");
  if (j && isLiveJob(j)) ran.current = j.id;
  const now = useNow(tick(isLiveJob(j))),
    progress = useLoadJobProgress(
      j && (isLiveJob(j) || (j.status === "succeeded" && ran.current === j.id))
        ? j
        : undefined,
    );
  const version = useQuery({
    ...ontologyQueries.version(id, o, l?.versionId || ""),
    enabled: !!l?.versionId,
  });
  const { tables, bundle } = useLoadPlan(version.data?.version);
  const rules = rulesOf(version.data?.version);
  // The current load's subgraphs (rows to reload), and the loads a failed
  // reload's full load is among.
  const loads = useQuery({
    ...ontologyQueries.loads(id, o),
    enabled: !!l?.current && !!l.subgraphs?.length,
  });
  const currentVersion = useQuery({
    ...ontologyQueries.version(id, o, ontology.currentVersionId || ""),
    enabled: !!ontology.currentVersionId,
  }).data?.version;
  // A load that just ended changed the ontology and its documents.
  const wasLive = useRef(false);
  useEffect(() => {
    if (isLiveJob(j)) wasLive.current = true;
    else if (j && wasLive.current) {
      wasLive.current = false;
      void qc.invalidateQueries({ queryKey: [id, "ontology", o] });
    }
  }, [j?.status]);
  // Documents are read while it runs: keep their states current.
  useEffect(() => {
    if (isLiveJob(j) && j?.phase === "documents")
      void qc.invalidateQueries({ queryKey: [id, "ontology", o, "documents"] });
  }, [j?.progress?.documentsDone, j?.phase]);
  const crumbs = [
    { label: "Ontologies", to: paths.ontologies() },
    { label: ontologyName(ontology), to: paths.ontology(o) },
    { label: "Data loads", to: paths.loads(o) },
  ];
  if (query.isPending)
    return (
      <Page>
        <PageHeader
          breadcrumbs={crumbs}
          eyebrow="Data load"
          loading={{ meta: true }}
        />
        <SkeletonText lines={6} />
      </Page>
    );
  if (!l || !j)
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title="Load unavailable" />
        <EmptyState
          icon={DatabaseZap}
          title={
            query.error instanceof ApiError && query.error.status === 404
              ? "This load was deleted, or isn’t this ontology’s"
              : "Couldn’t load this load"
          }
          text={errorText(query.error)}
          action={<ButtonLink to={paths.loads(o)}>All loads</ButtonLink>}
        />
      </Page>
    );
  // Its People enrichment step: the load job's.
  const e = j.kind === "load" ? l.enrichment : undefined,
    looking = lookingUp(j, e),
    outcome =
      l.enrichment && !l.jobs?.some((x) => x.kind === "load" && isLiveJob(x))
        ? enrichmentOutcome(l.enrichment, Date.now(), stoppedWaiting(l))
        : undefined;
  const stop = async () => {
    setStopping(true);
    try {
      await stopLoadEnrichment(id, o, l.id);
      notify("Stopping the lookups");
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
    } catch (err) {
      notify(errorText(err), err);
    } finally {
      setStopping(false);
    }
  };
  const badge = jobBadge(j, e),
    p = j.progress || {},
    phase = ["provisioning", "ingest", "documents", "finishing"].indexOf(
      j.phase || "provisioning",
    );
  // Its tables, read during the ingest, and the documents, read after. An
  // extract reads only documents uploaded since the tables were loaded.
  const extract = j.kind === "extract";
  const tableItems: FeedItem[] = (extract ? [] : tables).map((t) => ({
    id: t.sourceId,
    name: t.info?.table || t.sourceId,
    source: t.info?.kind || "upload",
    group: t.info?.connector || "Tables",
    rows: t.info?.rows,
    status:
      j.status === "succeeded" || (j.status !== "queued" && phase > 1)
        ? "ready"
        : j.status === "running" && phase === 1
          ? "loading"
          : "pending",
  }));
  const uploaded = (documents.data?.documents || []).filter(
    (d) => d.status === "uploaded",
  );
  // What the load made of every document it holds, as the WFE counted it: a
  // job's progress counts a document it only stored as done.
  const totals = loadDocumentTotals(l);
  const docItems: FeedItem[] = uploaded.map((d) => ({
    id: d.id,
    name: d.name || d.id,
    source: "upload",
    group: "Documents",
    // A document's extraction is the current load's; another load's
    // documents are as far as its job got. While a job reads documents,
    // those it hasn't recorded are loading. Once no job is live, one the
    // model failed was not read; of another load, whose documents' rows the
    // page doesn't have, every one is unread only when it read none.
    status:
      l.current && d.extraction && d.extraction.status !== "failed"
        ? "ready"
        : !l.current && j.status === "succeeded"
          ? "ready"
          : j.status === "running" && j.phase === "documents"
            ? "loading"
            : isLiveJob(j)
              ? "pending"
              : l.current || totals?.read === 0
                ? "unread"
                : "ended",
  }));
  const reviews = uploaded.reduce(
    (n, d) => n + (d.extraction?.reviews || 0),
    0,
  );
  // The WFE's words for a retry whose tables were re-synced meanwhile.
  const changed = /synced again while this load was written/i.test(
    j.error || "",
  );
  // A reload of some subgraphs of this load, or one moving it to another
  // version, in words; a failed one that asks for a full load.
  const reloadText = reloadJobText(j, l)?.replace(/`/g, ""),
    fullLoad = j.kind === "reload" && needsFullLoad(j.error);
  const retry = loadRetry(j, ontology.createdAt, now);
  // Turned away by paused queries, waiting to try again or for good.
  const paused = loadPaused(j);
  const loadBadgeShown = loadBadge(l);
  const unread = loadUnreadText(l, now);
  const leftOut = loadRowsLeftOut(l);
  // The documents it found too large: the WFE records only the code, on the
  // current load's documents (`unread` counts the model's failures alone).
  const tooLarge = l.current
    ? (documents.data?.documents || []).filter(isTooLarge).length
    : 0;
  return (
    <Page>
      <PageHeader
        breadcrumbs={[...crumbs, { label: "Load" }]}
        eyebrow="Data load"
        title={`Version ${version.data?.version?.version ?? loadVersion(l).replace(/^v/, "")}`}
        documentTitle="Load"
        meta={
          <>
            <StatusBadge
              status={loadBadgeShown.status}
              label={loadBadgeShown.label}
            />
            {l.current && <StatusBadge status="healthy" label="Current" />}
            <RelativeTime value={j.createdAt || ""} prefix="Requested " />
            {jobDuration(j, now) && <span>Took {jobDuration(j, now)}</span>}
            {SHOWS_COST && <span>{formatUsd(j.usdMicros)} spent</span>}
          </>
        }
        actions={
          (l.status === "ready" || l.status === "partial") && (
            <>
              {rules && (
                <ButtonLink
                  icon={ShieldAlert}
                  to={paths.loadRuleBreaks(o, l.id)}
                >
                  Rule breaks
                </ButtonLink>
              )}
              <ButtonLink
                to={withLoad(paths.explore(o), l.current ? null : l.id)}
              >
                Open Explorer
              </ButtonLink>
              <ButtonLink
                variant="primary"
                iconRight={ArrowRight}
                to={withLoad(
                  paths.ask(o, { new: true }),
                  l.current ? null : l.id,
                )}
              >
                Ask a question
              </ButtonLink>
            </>
          )
        }
      />
      <div className="on-stack">
        {l.current &&
          (l.status === "ready" || l.status === "partial") &&
          !isLiveJob(j) && (
            <Panel title="Ask about your data">
              <AskStart
                load={l}
                where="load"
                asked={asked}
                onAsked={setAsked}
              />
            </Panel>
          )}
        {looking && (
          <Callout
            icon={UserSearch}
            live
            title="Looking up people"
            text={`${enrichmentStepText(e!)}. Tables load next.`}
            action={
              canManage(role) && (
                <Button
                  size="sm"
                  pending={stopping}
                  onClick={() => void stop()}
                >
                  Stop looking up
                </Button>
              )
            }
          />
        )}
        {outcome && (
          <Callout
            icon={UserSearch}
            tone="muted"
            title="People enrichment"
            text={outcome.text}
            action={
              outcome.cap && (
                <ButtonLink size="sm" to={paths.peopleEnrichment()}>
                  Credit cap
                </ButtonLink>
              )
            }
          />
        )}
        {retry?.kind === "starting" && (
          <Callout
            icon={LoaderCircle}
            live
            title="Your new database is starting"
            text={`Starting ${ontology.databaseName ? `the ${ontology.databaseName} database` : "the database"} may take a few minutes. The load tries again automatically once it’s ready.`}
          />
        )}
        {retry?.kind === "indexing" && (
          <Callout
            icon={LoaderCircle}
            live
            title="Building the database’s indexes"
            text="Helix builds the database’s indexes before it writes. The load carries on by itself once they’re ready."
          />
        )}
        {paused && (j.status === "queued" || j.status === "failed") && (
          <DatabasePaused
            then={
              // Once queries resume, a load that gave up goes on, or is
              // loaded again.
              j.status === "failed" && (
                <>
                  <ContinueButton load={l} size="md" />
                  {version.data?.version?.isCurrent && (
                    <LoadButton
                      version={version.data.version}
                      variant="secondary"
                      label="Load again"
                    />
                  )}
                </>
              )
            }
          />
        )}
        {retry?.kind === "failed" && (
          <Callout
            icon={RotateCcw}
            title="An attempt failed. Helix will try again"
            text={sentence(retry.reason)}
          />
        )}
        {j.status === "failed" && !paused && (
          <Callout
            icon={TriangleAlert}
            tone="danger"
            title={
              changed
                ? "The tables changed while it ran"
                : j.kind === "reload"
                  ? "The reload failed"
                  : "The load failed"
            }
            text={
              changed ? (
                "Its tables were synced again while it loaded them, so it stopped. Start a new load: it reads the tables as they are now, beside this one."
              ) : j.error && j.kind === "reload" ? (
                <Ticked text={sentence(j.error)} />
              ) : j.error ? (
                // The WFE's copy may say where an owner fixes it.
                <SettingsLinked text={sentence(j.error)} />
              ) : (
                "It stopped without saying why. What it wrote before stopping stays in the database until the load is deleted."
              )
            }
            action={
              fullLoad && currentVersion?.isCurrent ? (
                <LoadButton
                  version={currentVersion}
                  size="sm"
                  variant="secondary"
                  label={`Load v${currentVersion.version} in full`}
                />
              ) : l.continuable ? (
                <span className="on-card-actions">
                  <ContinueButton load={l} />
                  {version.data?.version?.isCurrent && (
                    <LoadButton
                      version={version.data.version}
                      size="sm"
                      variant="secondary"
                      label="Load again"
                    />
                  )}
                </span>
              ) : (
                (changed || (l.unread?.documents ?? 0) > 0) &&
                version.data?.version?.isCurrent && (
                  <LoadButton
                    version={version.data.version}
                    size="sm"
                    variant="secondary"
                  />
                )
              )
            }
          />
        )}
        {unread && (
          <Callout
            icon={TriangleAlert}
            title={loadBadge(l).label}
            text={unread}
            action={
              (l.current || l.continuable) && (
                <span className="on-card-actions">
                  {l.current && (
                    <ButtonLink
                      size="sm"
                      variant="ghost"
                      to={paths.ontologyConnections(o, "failed")}
                    >
                      See what wasn’t read
                    </ButtonLink>
                  )}
                  <ContinueButton load={l} />
                </span>
              )
            }
          />
        )}
        {leftOut && (
          <Callout
            icon={TriangleAlert}
            title={leftOut.title}
            text={leftOut.text}
          >
            {leftOut.examples.length > 0 && (
              <ul className="on-left-out" aria-label="Why, for a few of them">
                {leftOut.examples.map((e, i) => (
                  <li key={i}>
                    <Ticked text={e} />
                  </li>
                ))}
              </ul>
            )}
          </Callout>
        )}
        {tooLarge > 0 && (
          <Callout
            icon={TriangleAlert}
            title={`${plural(tooLarge, "document")} too large to read`}
            text={tooLargeText(tooLarge)}
            action={
              <ButtonLink size="sm" to={paths.ontologyConnections(o, "failed")}>
                See what wasn’t read
              </ButtonLink>
            }
          />
        )}
        {j.status === "budget_exhausted" && !unread && (
          <Callout
            icon={CircleGauge}
            tone="muted"
            title="It stopped before reading every document"
            text={
              stoppedByAllowance(j.error) ? (
                <AllowanceStopped text={budgetStopText(j)} resumes />
              ) : (
                budgetStopText(j)
              )
            }
            action={<ContinueButton load={l} />}
          />
        )}
        {j.status === "succeeded" && !unread && (
          <Callout
            icon={CircleCheck}
            tone="muted"
            title={
              j.kind === "reload"
                ? `Reloaded ${kindLabel(j).replace(/^Subgraphs: /, "")}`
                : j.kind === "apply"
                  ? "Updated"
                  : "Loaded"
            }
            text={`${extract ? "" : `${plural(p.chunksDone || 0, "chunk")} of table rows and `}${plural(p.documentsDone || 0, "document")} written into ${ontology.databaseName || "the database"}${reviews ? `; ${plural(reviews, "item")} from your documents ${reviews === 1 ? "needs" : "need"} review` : ""}.`}
            action={
              reviews > 0 && (
                <ButtonLink
                  size="sm"
                  to={paths.ontologyConnections(o, "review")}
                >
                  Review documents
                </ButtonLink>
              )
            }
          />
        )}
        {totals && (
          <Callout
            icon={FolderOpen}
            tone={totals.notRead ? undefined : "muted"}
            title={loadSetsLine(totals)}
            text={loadDocumentsOutcome(
              totals,
              // Unnamed until the sets are read: an unknown id reads as deleted.
              sets.data ? scopeNames(totals.unreadSetIds, sets.data) : [],
            )}
            action={
              totals.notRead > 0 &&
              l.current && (
                <ButtonLink
                  size="sm"
                  to={paths.ontologyConnections(o, "out_of_scope")}
                >
                  See what wasn’t read
                </ButtonLink>
              )
            }
          />
        )}
        {progress && !looking && (
          <ProgressBar
            className="on-progress--page"
            progress={progress}
            id={j?.id}
            label={`Progress of ${loadVersion(l)}`}
          />
        )}
        {l.current && l.subgraphs?.length ? (
          <SubgraphsSection
            load={l}
            loads={loads.data?.loads || [l]}
            layout={bundle?.layout ?? { kind: "whole" }}
            currentVersion={currentVersion}
            offersLoad={loadOffered(currentVersion)}
            {...(canManage(role) && {
              onReload: (name: string) =>
                navigate(paths.reloadSubgraph(o, name)),
            })}
          />
        ) : null}
        <DataFeed
          items={[...tableItems, ...docItems]}
          steps={loadSteps(j, tableItems.length, e, stoppedWaiting(l))}
          unit={{ one: "source", many: "sources" }}
        />
        <DatesCovered load={l} />
        <Panel title="Details">
          <KeyValue
            columns={2}
            items={[
              {
                label: "Step",
                value:
                  isLiveJob(j) && !looking
                    ? reloadText
                      ? `${reloadText}: ${phaseLabel(j).toLowerCase()}`
                      : phaseLabel(j)
                    : badge.label,
              },
              { label: "Reads", value: kindLabel(j) },
              {
                label: "Started",
                value: j.startedAt && formatDate(j.startedAt),
              },
              {
                label: "Finished",
                value: j.finishedAt && formatDate(j.finishedAt),
              },
              { label: "Took", value: jobDuration(j, now) },
              { label: "Chunks loaded", value: String(p.chunksDone || 0) },
              {
                // What this job got through: a document it only stored
                // counts, so "read" is the load's own count below.
                label: "Documents done",
                // What the ontology reads, and how its current load holds each.
                value: (
                  <Link
                    to={paths.ontologyConnections(o)}
                    title="The ontology’s documents"
                  >
                    {`${p.documentsDone || 0}${p.documentsTotal ? ` of ${p.documentsTotal}` : ""}`}
                  </Link>
                ),
              },
              ...(totals
                ? [
                    {
                      label: "Documents read for facts",
                      value: `${formatNumber(totals.read)} of ${formatNumber(totals.documents)}`,
                    },
                    {
                      label: "Not read by this version",
                      value: formatNumber(totals.notRead),
                    },
                    {
                      // Once for each document that states the fact.
                      label: "Fact writes from documents",
                      value: formatNumber(totals.facts),
                    },
                    {
                      // Property values written as evidence, once for
                      // each document that states the value.
                      label: "Values written from documents",
                      value: formatNumber(totals.attributes),
                    },
                    {
                      // As the load wrote each document, settled since or not.
                      label: "Reviews left by documents",
                      value: formatNumber(totals.reviews),
                    },
                    {
                      // Nearly all of them are among the reviews.
                      label: "Names matched to no one record",
                      value: formatNumber(totals.unresolved),
                    },
                  ]
                : []),
              ...(SHOWS_COST
                ? [
                    {
                      label: "Spent reading documents",
                      value: formatUsd(j.usdMicros),
                    },
                  ]
                : []),
              ...(l.enrichment
                ? [
                    {
                      label: "Lookup credits",
                      value: formatNumber(Number(l.enrichment.credits || 0)),
                    },
                  ]
                : []),
              { label: "Database", value: ontology.databaseName },
              { label: "Load ID", value: l.id, mono: true },
            ]}
          />
        </Panel>
        <Panel
          title="Jobs"
          subtitle={
            jobTotals(l).count > (l.jobs?.length || 0)
              ? `The newest ${l.jobs?.length || 0} of the ${jobTotals(l).count} jobs run for this load.`
              : "Everything run for this load, newest first."
          }
        >
          <DataGrid<GraphJob>
            label="Jobs"
            rows={l.jobs || []}
            getRowKey={(x) => x.id}
            rowHeight={40}
            typeIcons={false}
            columns={[
              {
                key: "kind",
                label: "Job",
                width: 180,
                render: (x) => kindLabel(x),
              },
              {
                key: "status",
                label: "Status",
                width: 160,
                render: (x) => {
                  const b = jobBadge(
                    x,
                    x.kind === "load" ? l.enrichment : undefined,
                  );
                  return (
                    <StatusBadge status={b.status} label={b.label} size="sm" />
                  );
                },
              },
              {
                key: "createdAt",
                label: "Requested",
                width: 140,
                type: "timestamp",
                render: (x) => <RelativeTime value={x.createdAt || ""} />,
              },
              {
                key: "documents",
                label: "Documents done",
                width: 130,
                type: "integer",
                sortValue: (x) => x.progress?.documentsDone || 0,
                render: (x) => x.progress?.documentsDone || 0,
              },
              ...(SHOWS_COST
                ? [
                    {
                      key: "usdMicros",
                      label: "Cost",
                      width: 90,
                      type: "number" as const,
                      sortValue: (x: GraphJob) => Number(x.usdMicros || 0),
                      render: (x: GraphJob) => formatUsd(x.usdMicros),
                    },
                  ]
                : []),
              {
                key: "error",
                label: "Result",
                width: 220,
                sortable: false,
                render: (x) => {
                  const waits = loadRetry(x, ontology.createdAt, now)?.kind,
                    paused = loadPaused(x);
                  return paused ? (
                    <span
                      className="on-error-text on-cell-text"
                      title={QUERIES_PAUSED}
                    >
                      Queries paused
                    </span>
                  ) : waits === "starting" ? (
                    <span
                      className="on-muted on-cell-text"
                      title="Your new database is starting. The load tries again automatically once it’s ready."
                    >
                      Database starting
                    </span>
                  ) : waits === "indexing" ? (
                    <span
                      className="on-muted on-cell-text"
                      title="Helix builds the database’s indexes before it writes. The load carries on by itself once they’re ready."
                    >
                      Building indexes
                    </span>
                  ) : x.error ? (
                    <span
                      className="on-error-text on-cell-text"
                      title={x.error}
                    >
                      {x.error}
                    </span>
                  ) : (
                    <NoValue />
                  );
                },
              },
            ]}
          />
        </Panel>
      </div>
    </Page>
  );
}
