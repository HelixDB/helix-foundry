import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowRight,
  CircleCheck,
  CircleX,
  History,
  Mail,
  RotateCcw,
  TriangleAlert,
} from "lucide-react";
import type { OntologyGeneration } from "../../../shared/wfe";
import { ApiError, sentence } from "../../api";
import {
  ButtonLink,
  EmptyState,
  KeyValue,
  Page,
  PageHeader,
  Panel,
  SkeletonText,
  cx,
  formatDate,
  formatRelative,
  useNow,
} from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { connectorsQuery } from "../data/data-api";
import { documentSetQueries } from "../documents/documents-api";
import { SettingsLinked } from "../workspace/ai-gate";
import { generationPicks, generationTitle } from "./model";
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
  isLive,
  isRetrying,
  isUnderWay,
  isWaiting,
  ontologyQueries,
} from "./queries";
import { AnsweredQuestions, GenerationQuestions } from "./questions";
import { AskStart } from "./ask-start";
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
// or why it failed.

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

export function GenerationPage({ generationId }: { generationId: string }) {
  const { id, role } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    qc = useQueryClient();
  const query = useQuery(ontologyQueries.generation(id, o, generationId));
  const g = query.data?.generation;
  const now = useNow(tick(isLive(g))),
    progress = useGenerationProgress(id, o, isLive(g) ? g : undefined);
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
          text={query.error?.message}
          action={<ButtonLink to={paths.versions(o)}>All versions</ButtonLink>}
        />
      </Page>
    );
  if (g.revision)
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title={generationTitle(g)} />
        {g.revision.parentVersionId && (
          <ButtonLink to={paths.version(o, g.revision.parentVersionId, "edit")}>
            Parent version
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
    title = generationTitle(g);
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
  // The tables it drafts from, under their connectors, then its table
  // files, under their sets.
  const status =
    g.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" ? "pending" : "ready";
  const items: FeedItem[] = [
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
  const step = (label: string, done: boolean, active: boolean): FeedStep => ({
    label,
    status: done ? "done" : active ? "active" : "pending",
  });
  const running = g.status === "ONTOLOGY_GENERATION_STATUS_RUNNING",
    retrying = isRetrying(g),
    waiting =
      g.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" &&
      !retrying &&
      !answered;
  // A running draft reads its tables for its first few seconds, then
  // drafts; one carried on from answers drafts at once, once a worker has
  // picked it up again (until then, it waits for the agent).
  const resuming =
      answered && g.status === "ONTOLOGY_GENERATION_STATUS_QUEUED" && !retrying,
    drafting =
      (answered && running) ||
      (running && now - Date.parse(g.startedAt || g.createdAt || "") >= 4000);
  const steps: FeedStep[] = [
    step(
      waiting ? "Waiting for the agent" : "Picked up by the agent",
      running ||
        succeeded ||
        retrying ||
        asked ||
        ((failed || cancelled) && !!g.startedAt),
      waiting,
    ),
    step(
      `Reading ${sourcesText(g)}`,
      succeeded || drafting || asked,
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
      succeeded,
      drafting || resuming,
    ),
    step(
      succeeded && result.data?.version
        ? `Stored as version ${result.data.version.version}`
        : "Storing the draft as a new version",
      succeeded,
      false,
    ),
  ];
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
            <span title={formatDate(g.createdAt)}>
              Requested {formatRelative(g.createdAt || "", now)}
            </span>
            <span>{sourcesText(g)}</span>
            {(g.attempts || 0) > 1 && <span>{g.attempts} attempts</span>}
          </>
        }
        actions={
          loading ? (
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
            icon={Mail}
            tone="muted"
            title="Foundry loads it when it’s drafted"
            text="Once the draft is ready, Foundry makes it current and loads it, then emails you when you can ask it questions. You can leave this page."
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
            text="Foundry is loading it into its database, and emails you when you can ask it questions."
          />
        ) : (
          succeeded && (
            <Callout
              icon={CircleCheck}
              tone="muted"
              title={`Drafted version ${result.data?.version?.version ?? ""}`}
              text="It isn’t current yet. Review it, then make it current to use it in this workspace."
            />
          )
        )}
        {progress && (
          <ProgressBar
            className="on-progress--page"
            progress={progress}
            label={`Progress of ${title}`}
          />
        )}
        <DataFeed items={items} steps={steps} />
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
