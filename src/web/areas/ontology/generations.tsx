import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowRight,
  CircleCheck,
  CircleX,
  History,
  ListChecks,
  LoaderCircle,
  Mail,
  Play,
  Timer,
  RotateCcw,
  Sparkles,
  TriangleAlert,
} from "lucide-react";
import type { OntologyGeneration } from "../../../shared/wfe";
import { ApiError, sentence, errorText } from "../../api";
import {
  Button,
  ButtonLink,
  EmptyState,
  KeyValue,
  Page,
  PageHeader,
  Panel,
  RelativeTime,
  SkeletonText,
  cx,
  formatDate,
  useNow,
} from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { useSendsEmail } from "../../workspaces";
import { connectorsQuery } from "../data/data-api";
import { documentSetQueries } from "../documents/documents-api";
import { andList } from "../documents/model";
import { SettingsLinked } from "../workspace/ai-gate";
import {
  generationPicks,
  generationTitle,
  leftOutSetText,
  readAgentBundle,
  revisionKind,
  splitSourceText,
} from "./model";
import {
  agentStats,
  draftStage,
  failedCallNote,
  stoppedText,
} from "./progress";
import { RevisionEvidence } from "./version-edit";
import { ProgressBar, useGenerationProgress } from "./job-progress";
import { DataFeed, type FeedItem, type FeedStep } from "./ontology-scene";
import {
  ArrivalNotes,
  Callout,
  GenerationBadge,
  retryText,
  sourcesText,
} from "./parts";
import {
  generateOntology,
  isLive,
  isRetrying,
  isUnderWay,
  isWaiting,
  ontologyQueries,
} from "./queries";
import { AnsweredQuestions, GenerationQuestions } from "./questions";
import { AskStart } from "./ask-start";
import { proposalState } from "./plan-forms";
import { parseProposal } from "./plan-model";
import { ontologyName, useOntology } from "./scope";
import { useSources } from "./sources";

// /ontology/:ontologyId/generations/:generationId: one request to draft a
// version, polled while it is queued or running, shown as helix-foundry's
// data feed. One waiting for answers to the agent's questions is polled slowly:
// it shows them to answer (./questions.tsx), and once answered, carries on
// polled again, showing what was answered. Generations are listed among the versions (versions.tsx), named
// by their one-line title (generationTitle); the goal shows whole only on a
// generation's own page. A first draft (loadWhenReady) follows the load it
// queued (the oldest of its version's, from the loads list the scope polls):
// loading, then its one-click questions once it is ready (./ask-start.tsx),
// or why it failed. An AI draft's steps follow what its agent says it is
// doing (progress.ts), with its steps, spend, time and tables read against
// their caps; one that stopped early says why and what it left unchecked,
// and offers owners and admins to continue it from its draft (once, until
// the ontology's next generation) or to generate again from scratch.
//
// A planning generation (`propose`) has a page of its own
// (ProposalGeneration): a plan proposal reads "Proposing subgraphs" with
// its progress and gives way to its plan's page once its plan is stored; a
// failed or cancelled one says why and offers to propose again, or to draft
// the ontology whole, from the same sources. A split proposal's page is
// its version's split editor, which reads it.

const duration = (g: OntologyGeneration, now: number) => {
  if (!g.startedAt) return "";
  const s = Math.max(
    0,
    Math.round(
      ((g.finishedAt ? Date.parse(g.finishedAt) : now) -
        Date.parse(g.startedAt)) /
        1000,
    ),
  );
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${s % 60}s`;
};

// Live times tick every second; finished ones only need minutes.
const tick = (live: boolean) => (live ? 1000 : 30_000);

const step = (label: string, done: boolean, active: boolean): FeedStep => ({
  label,
  status: done ? "done" : active ? "active" : "pending",
});

// The tables a generation drafts from, under their connectors, then its
// table files, under their sets.
function feedItems(
  g: OntologyGeneration,
  sources: ReturnType<typeof useSources>,
): FeedItem[] {
  const status =
    g.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" ? "pending" : "ready";
  return [
    ...(g.tables || []).map((t): FeedItem => {
      const info = sources.resolve({
        kind: "table",
        connectorId: t.connectorId || "",
        table: t.table || "",
      });
      return {
        id: `${t.connectorId}/${t.table}`,
        name: t.table || "",
        source: info?.kind || "upload",
        group: info?.connector || t.connectorId,
        rows: info?.rows,
        status,
      };
    }),
    ...(g.documents || []).map((d): FeedItem => {
      const info = sources.byAgentId(d.id || "");
      return {
        id: d.id || "",
        name: info?.table || "A deleted file",
        source: "upload",
        group: info?.connector || "Documents",
        rows: info?.rows,
        status,
      };
    }),
  ];
}

export function GenerationPage({ generationId }: { generationId: string }) {
  const { id, role } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    qc = useQueryClient(),
    mailed = useSendsEmail();
  const query = useQuery(ontologyQueries.generation(id, o, generationId));
  const g = query.data?.generation;
  // A generation this page saw running keeps its bar once it succeeds, so
  // the bar finishes before it fades.
  const ran = useRef("");
  if (g && isLive(g)) ran.current = g.id;
  const now = useNow(tick(isLive(g))),
    progress = useGenerationProgress(
      id,
      o,
      g &&
        (isLive(g) ||
          (g.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" &&
            ran.current === g.id))
        ? g
        : undefined,
    );
  const sources = useSources(g?.tables),
    // Try again tells API sources from connectors by their kind, and their
    // own sets from other sets.
    connectors = useQuery(connectorsQuery(id)),
    sets = useQuery(documentSetQueries.list(id));
  const result = useQuery({
    ...ontologyQueries.version(id, o, g?.resultVersionId || ""),
    enabled: !!g?.resultVersionId,
  });
  // A first draft's load: queued as the draft was stored, the oldest of its
  // version's (the loads list is newest first).
  const firstDraft =
    g?.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" &&
    !!g.loadWhenReady &&
    !!g.resultVersionId;
  const loads = useQuery({
    ...ontologyQueries.loads(id, o),
    enabled: firstDraft,
  });
  const firstLoad = firstDraft
    ? loads.data?.loads?.findLast((l) => l.versionId === g.resultVersionId)
    : undefined;
  const [askedHere, setAskedHere] = useState<string | null>(null);
  const navigate = useNavigate(),
    [continuing, setContinuing] = useState(false),
    [continueError, setContinueError] = useState<unknown>(null);
  // A generation that just finished changes the versions and the list.
  const wasLive = useRef(false);
  useEffect(() => {
    if (isLive(g)) wasLive.current = true;
    else if (g && wasLive.current) {
      wasLive.current = false;
      void qc.invalidateQueries({ queryKey: [id, "ontology", o] });
    }
  }, [g?.status]);
  const crumbs = [
    { label: "Ontologies", to: paths.ontologies() },
    { label: ontologyName(ontology), to: paths.ontology(o) },
    { label: "Schema versions", to: paths.versions(o) },
  ];
  if (query.isPending)
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title="Generation" />
        <SkeletonText lines={6} />
      </Page>
    );
  if (!g)
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title="Generation unavailable" />
        <EmptyState
          icon={History}
          title={
            query.error instanceof ApiError && query.error.status === 404
              ? "This generation doesn’t exist in this ontology"
              : "Couldn’t load this generation"
          }
          text={errorText(query.error)}
          action={<ButtonLink to={paths.versions(o)}>All versions</ButtonLink>}
        />
      </Page>
    );
  if (g.propose) return <ProposalGeneration generation={g} crumbs={crumbs} />;
  if (g.revision)
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title={generationTitle(g)} />
        {g.revision.parentVersionId && (
          <ButtonLink
            to={paths.version(
              o,
              g.revision.parentVersionId,
              // Where it was made: the parent's Subgraphs tab, or its Edit tab.
              revisionKind(g) === "split" ? "subgraphs" : "edit",
            )}
          >
            Parent version
          </ButtonLink>
        )}
        {g.planStep?.planId && (
          <ButtonLink icon={ListChecks} to={paths.plan(o, g.planStep.planId)}>
            Open the plan
          </ButtonLink>
        )}
        <RevisionEvidence generation={g} />
        {g.resultVersionId && (
          <ButtonLink to={paths.version(o, g.resultVersionId)}>
            View new version
          </ButtonLink>
        )}
      </Page>
    );
  const failed = g.status === "ONTOLOGY_GENERATION_STATUS_FAILED",
    cancelled = g.status === "ONTOLOGY_GENERATION_STATUS_CANCELLED",
    succeeded = g.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
    needsInput = isWaiting(g),
    title = generationTitle(g),
    // A subgraph plan's step, which its plan drives.
    planStep = g.planStep?.planId ? g.planStep : null;
  // The agent asked questions, and they were answered: it carries on from
  // where it asked.
  const asked = (g.questions || []).length > 0,
    answered = (g.questions || []).some((q) => !!q.answer);
  // A first ontology's draft (loadWhenReady) was made current and its load
  // queued as it was stored, unless a version was current by then.
  const loading =
    succeeded &&
    !!g.loadWhenReady &&
    !!g.resultVersionId &&
    ontology.currentVersionId === g.resultVersionId;
  const items = feedItems(g, sources);
  const running = g.status === "ONTOLOGY_GENERATION_STATUS_RUNNING",
    retrying = isRetrying(g),
    failedCall = failedCallNote(g),
    p = g.progress,
    continued = !!g.continuedFromGenerationId || !!p?.continues,
    waiting =
      g.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" &&
      !retrying &&
      !answered &&
      !continued;
  // An AI draft's agent says what it is doing: reading, drafting, then
  // checking its draft on the data. Without that (the sample, or a draft
  // from before progress), a running draft reads its tables for its first
  // few seconds, then drafts. One carried on from answers, or continuing
  // from its draft, drafts at once once a worker has picked it up again
  // (until then, it waits for the agent).
  const stage = p ? draftStage(p.phase) : undefined,
    resuming =
      (answered || continued) &&
      g.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" &&
      !retrying,
    drafting =
      running &&
      (stage === undefined
        ? answered || now - Date.parse(g.startedAt || g.createdAt || "") >= 4000
        : stage >= 1),
    checking = running && stage === 2;
  const steps: FeedStep[] = [
    step(
      waiting ? "Waiting for the agent" : "Picked up by the agent",
      running ||
        succeeded ||
        retrying ||
        asked ||
        continued ||
        ((failed || cancelled) && !!g.startedAt),
      waiting,
    ),
    step(
      `Reading ${sourcesText(g)}${p?.tables ? ` · ${p.tablesRead || 0} of ${p.tables} read` : ""}`,
      succeeded || drafting || asked || resuming,
      running && !drafting,
    ),
    ...(asked
      ? [
          step(
            needsInput
              ? "Waiting for your answers"
              : answered
                ? "Answered the agent’s questions"
                : "Asked you questions",
            answered,
            needsInput,
          ),
        ]
      : []),
    step(
      resuming ? "Waiting for the agent" : "Drafting types, links and mappings",
      succeeded || checking,
      (drafting && !checking) || resuming,
    ),
    ...(p ? [step("Checking the draft on the data", succeeded, checking)] : []),
    step(
      succeeded && result.data?.version
        ? `Stored as version ${result.data.version.version}`
        : "Storing the draft as a new version",
      succeeded,
      false,
    ),
  ];
  // A draft that stopped early: why, and the sources it hadn't checked yet,
  // from its version's left_out.
  const stopped = succeeded ? stoppedText(p) : "",
    bundle =
      stopped && result.data?.version
        ? readAgentBundle(result.data.version.definition)
        : undefined,
    unchecked = (bundle?.leftOut || [])
      .filter((l) => l.because?.kind === "not_assessed")
      .map((l) => {
        const { sourceId, rest } = splitSourceText(l.what),
          info = sourceId ? sources.byAgentId(sourceId) : undefined;
        return info
          ? `${info.table}${rest ? `.${rest}` : ""}`
          : leftOutSetText(l.what, sets.data || []);
      });
  const continueDraft = async () => {
    setContinuing(true);
    setContinueError(null);
    try {
      // A first draft (loadWhenReady) that stopped early still owes its
      // load: its continue asks for it while no version is current, and
      // without it when the person may not write the database.
      const continueWith = (loadWhenReady: boolean) =>
        generateOntology(id, o, {
          continueGenerationId: g.id,
          ...(loadWhenReady && { loadWhenReady }),
        });
      const load = !!g.loadWhenReady && !ontology.currentVersionId;
      const r = await continueWith(load).catch((e: unknown) => {
        if (load && e instanceof ApiError && e.status === 403)
          return continueWith(false);
        throw e;
      });
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      navigate(paths.generation(o, r.generation!.id));
    } catch (e) {
      setContinueError(e);
    } finally {
      setContinuing(false);
    }
  };
  return (
    <Page>
      <PageHeader
        className="on-titled"
        breadcrumbs={[...crumbs, { label: title }]}
        eyebrow="Ontology generation"
        title={
          <span className="on-title" title={title}>
            {title}
          </span>
        }
        documentTitle={title}
        meta={
          <>
            <GenerationBadge generation={g} />
            <RelativeTime value={g.createdAt || ""} prefix="Requested " />
            <span>{sourcesText(g)}</span>
            {(g.attempts || 0) > 1 && <span>{g.attempts} attempts</span>}
            {g.continuedFromGenerationId && (
              <Link to={paths.generation(o, g.continuedFromGenerationId)}>
                Continues an earlier draft
              </Link>
            )}
            {planStep && (
              <Link to={paths.plan(o, planStep.planId!)}>
                A step of a subgraph plan
              </Link>
            )}
          </>
        }
        actions={
          // A plan's step is tried again or continued from its plan.
          planStep && !(succeeded && g.resultVersionId) ? (
            <ButtonLink icon={ListChecks} to={paths.plan(o, planStep.planId!)}>
              Open the plan
            </ButtonLink>
          ) : loading ? (
            <ButtonLink
              variant="primary"
              iconRight={ArrowRight}
              to={paths.ontology(o)}
            >
              Open {ontologyName(ontology)}
            </ButtonLink>
          ) : succeeded && g.resultVersionId ? (
            <ButtonLink
              variant="primary"
              iconRight={ArrowRight}
              to={paths.version(o, g.resultVersionId)}
            >
              Review version {result.data?.version?.version ?? ""}
            </ButtonLink>
          ) : (failed || cancelled) &&
            canManage(role) &&
            connectors.data &&
            sets.data ? (
            <ButtonLink
              icon={RotateCcw}
              to={paths.generate(o, {
                // Its own goal, none included: never the current version's.
                goal: g.goal ?? "",
                // Its connectors, its API sources apart, each in the mode
                // it read, and the other sets it read; none read none.
                ...generationPicks(
                  g,
                  connectors.data.connectors || [],
                  sets.data,
                ),
              })}
            >
              {failed ? "Try again" : "Generate again"}
            </ButtonLink>
          ) : undefined
        }
      />
      <div className="on-stack">
        <ArrivalNotes />
        {retrying && (
          <Callout
            icon={RotateCcw}
            title="An attempt failed. Helix will try again"
            text={retryText(g, now)}
          />
        )}
        {failedCall && (
          // Helix's copy may say where an owner fixes it.
          <Callout
            icon={TriangleAlert}
            title="The last model call failed"
            text={<SettingsLinked text={sentence(failedCall)} />}
          />
        )}
        {failed && (
          <Callout
            icon={TriangleAlert}
            tone="danger"
            title="The draft failed"
            text={
              g.error ? (
                // The WFE's copy may say where an owner fixes it.
                <SettingsLinked text={sentence(g.error)} />
              ) : (
                "The agent stopped without saying why."
              )
            }
          />
        )}
        {stopped && (
          <Callout
            icon={TriangleAlert}
            title="Stopped early"
            text={[
              stopped,
              result.data?.version
                ? `Version ${result.data.version.version} is the last complete draft it made.`
                : "",
              unchecked.length
                ? `It hadn’t checked ${andList(unchecked.length > 3 ? [...unchecked.slice(0, 3), `${unchecked.length - 3} more`] : unchecked)} yet.`
                : "",
              g.continuable && !planStep && canManage(role)
                ? "Continue picks up from that draft with a fresh budget; generating again starts over."
                : "",
            ]
              .filter(Boolean)
              .join(" ")}
            action={
              canManage(role) &&
              !planStep && (
                <>
                  {g.continuable && (
                    <Button
                      size="sm"
                      variant="primary"
                      icon={Play}
                      pending={continuing}
                      onClick={() => void continueDraft()}
                    >
                      Continue
                    </Button>
                  )}
                  {connectors.data && sets.data && (
                    <ButtonLink
                      size="sm"
                      icon={RotateCcw}
                      to={paths.generate(o, {
                        goal: g.goal ?? "",
                        ...generationPicks(
                          g,
                          connectors.data.connectors || [],
                          sets.data,
                        ),
                      })}
                    >
                      Regenerate
                    </ButtonLink>
                  )}
                </>
              )
            }
          />
        )}
        {!!continueError && (
          <Callout
            icon={TriangleAlert}
            tone="danger"
            title="Couldn’t continue the draft"
            text={errorText(continueError) || "Try again."}
          />
        )}
        {needsInput && <GenerationQuestions generation={g} />}
        {cancelled && (
          <Callout
            icon={CircleX}
            tone="muted"
            title="Cancelled"
            text="Nothing was drafted. Generate again whenever you’re ready."
          />
        )}
        {isUnderWay(g) && g.loadWhenReady && (
          <Callout
            icon={mailed ? Mail : Timer}
            tone="muted"
            title="Foundry loads it when it’s drafted"
            text={
              mailed
                ? "Once the draft is ready, Foundry makes it current and loads it, then emails you when you can ask it questions. You can leave this page."
                : "Once the draft is ready, Foundry makes it current and loads it. You can leave this page and come back to ask it questions."
            }
          />
        )}
        {loading &&
        (firstLoad?.status === "ready" || firstLoad?.status === "partial") ? (
          <>
            <Callout
              icon={CircleCheck}
              tone="muted"
              title={`Drafted version ${result.data?.version?.version ?? ""}, now current and loaded`}
              text="Ask it the questions it was drafted to answer."
            />
            <Panel title="Ask about your data">
              <AskStart
                load={firstLoad}
                where="generation"
                asked={askedHere}
                onAsked={setAskedHere}
              />
            </Panel>
          </>
        ) : loading && firstLoad?.status === "failed" ? (
          <Callout
            icon={TriangleAlert}
            tone="danger"
            title="The load failed"
            text={
              firstLoad.jobs?.[0]?.error ? (
                // The WFE's copy may say where an owner fixes it.
                <SettingsLinked text={sentence(firstLoad.jobs[0].error)} />
              ) : (
                "It stopped without saying why."
              )
            }
            action={
              <ButtonLink size="sm" to={paths.load(o, firstLoad.id)}>
                See why
              </ButtonLink>
            }
          />
        ) : loading ? (
          <Callout
            icon={CircleCheck}
            tone="muted"
            title={`Drafted version ${result.data?.version?.version ?? ""}, now current`}
            text={
              mailed
                ? "Foundry is loading it into its database, and emails you when you can ask it questions."
                : "Foundry is loading it into its database. Ask it questions once it’s loaded."
            }
          />
        ) : (
          succeeded &&
          (g.resultVersionId &&
          ontology.currentVersionId === g.resultVersionId ? (
            <Callout
              icon={CircleCheck}
              tone="muted"
              title={`Drafted version ${result.data?.version?.version ?? ""}, now current`}
              text="Reads and new loads use it."
            />
          ) : (
            <Callout
              icon={CircleCheck}
              tone="muted"
              title={`Drafted version ${result.data?.version?.version ?? ""}`}
              text="It isn’t current yet. Review it, then make it current to use it in this workspace."
            />
          ))
        )}
        {progress && (
          <ProgressBar
            className="on-progress--page"
            progress={progress}
            id={g.id}
            label={`Progress of ${title}`}
          />
        )}
        <DataFeed items={items} steps={steps} />
        {p && (
          <Panel title="The agent">
            <KeyValue columns={2} items={agentStats(p)} />
          </Panel>
        )}
        {g.goal?.trim() && <Goal goal={g.goal.trim()} />}
        {!needsInput && <AnsweredQuestions generation={g} />}
        <Panel title="Details">
          <KeyValue
            columns={2}
            items={[
              {
                label: "Started",
                value: g.startedAt && formatDate(g.startedAt),
              },
              {
                label: "Finished",
                value: g.finishedAt && formatDate(g.finishedAt),
              },
              { label: "Took", value: duration(g, now) },
              {
                // The agent drafts afresh: it does not build on this version.
                label: "Current when requested",
                value: g.baseVersionId ? (
                  <Link to={paths.version(o, g.baseVersionId)}>
                    See that version
                  </Link>
                ) : (
                  "No version was current"
                ),
              },
              { label: "Model", value: g.model, mono: true },
              { label: "Generation ID", value: g.id, mono: true },
            ]}
          />
        </Panel>
      </div>
    </Page>
  );
}

/**
 * A planning generation's page: "Proposing subgraphs" with its progress
 * until its plan is stored, then the plan's page (a `replace`, so Back
 * skips this one); a split proposal's, its version's split editor; a
 * failure or a cancel, why, with Try again (Generate's Plan subgraphs) and
 * Draft as one instead (Generate's One draft), from the same goal and
 * sources.
 */
function ProposalGeneration({
  generation: g,
  crumbs,
}: {
  generation: OntologyGeneration;
  crumbs: { label: string; to: string }[];
}) {
  const { id, role } = useWorkspace(),
    { id: o } = useOntology(),
    navigate = useNavigate();
  const now = useNow(tick(isLive(g))),
    progress = useGenerationProgress(id, o, isLive(g) ? g : undefined),
    sources = useSources(g.tables),
    connectors = useQuery(connectorsQuery(id)),
    sets = useQuery(documentSetQueries.list(id));
  const result = parseProposal(g.proposal),
    state = proposalState(
      g,
      result?.status === "failed" ? result.error : undefined,
    )!;
  const to =
    state.kind === "plan"
      ? paths.plan(o, state.planId)
      : state.kind === "split"
        ? paths.splitEditor(o, state.versionId, g.id)
        : null;
  useEffect(() => {
    if (to) navigate(to, { replace: true });
  }, [to]);
  const title = "Proposing subgraphs";
  if (to)
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title={title} />
        <SkeletonText lines={4} />
      </Page>
    );
  const running = g.status === "ONTOLOGY_GENERATION_STATUS_RUNNING",
    waiting = g.status === "ONTOLOGY_GENERATION_STATUS_QUEUED",
    ended = state.kind === "failed" || state.kind === "cancelled",
    stage = g.progress ? draftStage(g.progress.phase) : undefined,
    proposing = running && (stage === undefined || stage >= 1);
  const steps: FeedStep[] = [
    step(
      waiting ? "Waiting for the agent" : "Picked up by the agent",
      running || (ended && !!g.startedAt),
      waiting,
    ),
    step(`Reading ${sourcesText(g)}`, proposing, running && !proposing),
    step("Proposing subgraphs to draft in turn", false, proposing),
    step("Storing the plan for you to review", false, false),
  ];
  // Again from the same goal and sources: planned, or whole.
  const again =
    ended && canManage(role) && connectors.data && sets.data
      ? {
          goal: g.goal ?? "",
          ...generationPicks(g, connectors.data.connectors || [], sets.data),
        }
      : null;
  return (
    <Page>
      <PageHeader
        breadcrumbs={[...crumbs, { label: title }]}
        eyebrow="Subgraph plan"
        title={title}
        documentTitle={title}
        meta={
          <>
            <GenerationBadge generation={g} />
            <RelativeTime value={g.createdAt || ""} prefix="Requested " />
            <span>{sourcesText(g)}</span>
            {(g.attempts || 0) > 1 && <span>{g.attempts} attempts</span>}
          </>
        }
        actions={
          again && (
            <ButtonLink
              icon={RotateCcw}
              to={paths.generate(o, { ...again, mode: "plan" })}
            >
              Try again
            </ButtonLink>
          )
        }
      />
      <div className="on-stack">
        <ArrivalNotes />
        {isRetrying(g) && (
          <Callout
            icon={RotateCcw}
            title="An attempt failed. Helix will try again"
            text={retryText(g, now)}
          />
        )}
        {state.kind === "failed" && (
          <Callout
            icon={TriangleAlert}
            tone="danger"
            title="The proposal failed"
            text={<SettingsLinked text={sentence(state.error)} />}
            action={
              again && (
                <ButtonLink
                  size="sm"
                  icon={Sparkles}
                  to={paths.generate(o, again)}
                >
                  Draft as one instead
                </ButtonLink>
              )
            }
          />
        )}
        {state.kind === "cancelled" && (
          <Callout
            icon={CircleX}
            tone="muted"
            title="Cancelled"
            text="No plan was proposed. Propose again, or draft the ontology as one, whenever you’re ready."
            action={
              again && (
                <ButtonLink
                  size="sm"
                  icon={Sparkles}
                  to={paths.generate(o, again)}
                >
                  Draft as one instead
                </ButtonLink>
              )
            }
          />
        )}
        {state.kind === "live" && (
          <Callout
            icon={LoaderCircle}
            tone="muted"
            live
            title="The agent is proposing subgraphs"
            text="It groups your sources into subgraphs to draft one at a time. The plan opens here once it’s ready, for you to review before anything is drafted. You can leave this page."
          />
        )}
        {progress && (
          <ProgressBar
            className="on-progress--page"
            progress={progress}
            label={`Progress of ${title}`}
          />
        )}
        <DataFeed items={feedItems(g, sources)} steps={steps} />
        {g.goal?.trim() && <Goal goal={g.goal.trim()} />}
        <Panel title="Details">
          <KeyValue
            columns={2}
            items={[
              {
                label: "Started",
                value: g.startedAt && formatDate(g.startedAt),
              },
              {
                label: "Finished",
                value: g.finishedAt && formatDate(g.finishedAt),
              },
              { label: "Took", value: duration(g, now) },
              { label: "Model", value: g.model, mono: true },
              { label: "Generation ID", value: g.id, mono: true },
            ]}
          />
        </Panel>
      </div>
    </Page>
  );
}

/** The goal as it was written, four lines of it until the rest is asked for. */
function Goal({ goal }: { goal: string }) {
  const [open, setOpen] = useState(false),
    [long, setLong] = useState(false),
    text = useRef<HTMLParagraphElement>(null);
  // Whether the clamp hides any of it, at the panel's width.
  useLayoutEffect(() => {
    const el = text.current;
    if (!el || open) return;
    const measure = () => setLong(el.scrollHeight > el.clientHeight + 1);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, [goal, open]);
  return (
    <Panel title="Goal">
      <p
        ref={text}
        id="on-goal-text"
        className={cx("on-goal-text", !open && "is-clamped")}
      >
        {goal}
      </p>
      {long && (
        <button
          type="button"
          className="on-link on-more"
          aria-expanded={open}
          aria-controls="on-goal-text"
          onClick={() => setOpen(!open)}
        >
          {open ? "Show less" : "Show more"}
        </button>
      )}
    </Panel>
  );
}
