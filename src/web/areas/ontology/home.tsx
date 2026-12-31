import { useEffect, useMemo, useState } from "react";
import { Link, useLocation, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Database, FileText, Shapes, Sparkles } from "lucide-react";
import {
  Button,
  ButtonLink,
  EmptyState,
  Page,
  PageHeader,
  Panel,
  RelativeTime,
  SkeletonText,
  SourceLogo,
  StatusBadge,
  Tag,
  plural,
  usePreview,
} from "../../kit";
import type {
  FoundryLoadConnector,
  OntologyVersion,
} from "../../../shared/wfe";
import { paths } from "../../paths";
import { RefreshFailed, canManage, useWorkspace } from "../../ui";
import { PartNote } from "../explore/part-note";
import { ReviewNotice } from "../reviews/notice";
import { liveRead } from "../documents/model";
import { projectsQuery } from "./databases-api";
import { formatLabel, versionFormat } from "./format";
import { GraphView } from "./graph";
import {
  agentGraph,
  foundryGraph,
  freshnessBadge,
  loadVersion,
  readAgentBundle,
  readFoundry,
  type AgentBundle,
  type Graph,
} from "./model";
import { AskStart } from "./ask-start";
import {
  ArrivalNotes,
  GenerateButton,
  LiveGeneration,
  lastLoadBadge,
  sourceLabel,
} from "./parts";
import {
  LiveLoad,
  LoadButton,
  LoadsSection,
  NotLoaded,
  loadOffered,
} from "./loads";
import { useReloadParam } from "./reload-param";
import { DeleteOntology } from "./ontologies";
import { PlanCallout } from "./plan-live";
import { ontologyQueries } from "./queries";
import { ontologyName, useOntology, useOntologySetup } from "./scope";
import { ReadyToReview, SetupFlow } from "./setup";
import { useSources } from "./sources";
import { SchemaSkeleton } from "./suggested-ontology";
import { SubgraphFilter, useSubgraphParam } from "./use-subgraph";
import { VersionsSection } from "./versions";
import { errorText } from "../../api";

// /ontology/:ontologyId: one ontology's current version drawn as a graph, as
// helix-foundry's Ontology page draws the published one, with what is
// generating or loading, whether its database holds the current version,
// what the current load left for a person (../reviews/notice.tsx), and any
// newer version waiting for review above it. Until the ontology is
// set up (useOntologySetup), its setup's steps come
// first, in one card open where it is, with Set up with your agent in its
// head (./setup.tsx); without a current version they are the page. Its header says which database (and project) it is bound
// to, how its last load went and when it was created, and links to the
// documents it reads (the workspace's, in its version's sets). Below the
// graph, its schema versions (#versions, ./versions.tsx) and data loads
// (#loads, ./loads.tsx), each once it has one; ?new-load=1 opens the Load
// dialog. A grantee (restricted to what source grants give) sees only the
// schema its shared load holds (SharedOntologyHome).

export function OntologyHome() {
  return useWorkspace().grantee ? <SharedOntologyHome /> : <OntologyOverview />;
}

/**
 * A version's graph, in either format, with an agent draft's bundle: its
 * subgraphs, when it is split into any, are how its graph is drawn.
 */
const drawingOf = (
  v: OntologyVersion,
): { graph: Graph; bundle?: AgentBundle } => {
  if (versionFormat(v) !== "agent_bundle")
    return { graph: foundryGraph(readFoundry(v.definition)) };
  const bundle = readAgentBundle(v.definition);
  return { graph: agentGraph(bundle), bundle };
};

/**
 * The version drawn, read through `?subgraph=`: the filter above the graph
 * (nothing for a version without subgraphs) and the graph. `v` is undefined
 * while it is being read, and null when there is none.
 */
function useDrawing(v: OntologyVersion | null | undefined) {
  const drawing = useMemo(() => (v ? drawingOf(v) : undefined), [v]);
  const [subgraph, setSubgraph] = useSubgraphParam(
    v === undefined
      ? undefined
      : (drawing?.bundle?.layout ?? { kind: "whole" }),
  );
  return { drawing, subgraph, setSubgraph };
}

/**
 * A grantee's overview: the types and links of the version its shared load
 * holds, read only, and Ask. The ontology's database, versions, loads and
 * setup aren't the grantee's to see (the WFE leaves them out).
 */
function SharedOntologyHome() {
  const { id } = useWorkspace(),
    { id: o, ontology } = useOntology();
  // The one load a grantee reads: the current one its grants cover.
  const loads = useQuery(ontologyQueries.loads(id, o)),
    load = loads.data?.loads?.[0];
  const version = useQuery({
    ...ontologyQueries.version(id, o, load?.versionId || ""),
    enabled: !!load?.versionId,
  });
  // Read alone, it says how fresh the connectors of its tables are.
  const alone = useQuery({
    ...ontologyQueries.load(id, o, load?.id || ""),
    enabled: !!load?.id,
  });
  const sources = useSources();
  const v = version.data?.version;
  const { drawing, subgraph, setSubgraph } = useDrawing(v || undefined);
  const failed = loads.error || version.error;
  return (
    <Page width="wide">
      <PageHeader
        className="on-overview-head"
        breadcrumbs={[{ label: "Ontologies", to: paths.ontologies() }]}
        title={ontologyName(ontology)}
        subtitle="Shared with you: the types and links its current load holds."
        meta={
          ontology.currentLoad && (
            <span>
              Load {loadVersion(ontology.currentLoad)}
              {ontology.currentLoad.finishedAt && (
                <RelativeTime
                  value={ontology.currentLoad.finishedAt}
                  prefix=", "
                />
              )}
            </span>
          )
        }
        actions={
          <ButtonLink variant="primary" icon={Sparkles} to={paths.ask(o)}>
            Ask
          </ButtonLink>
        }
      />
      <PartNote />
      <SourceFreshness connectors={alone.data?.load.connectors} />
      {drawing && v ? (
        <>
          {drawing.bundle && (
            <SubgraphFilter
              layout={drawing.bundle.layout}
              value={subgraph}
              onChange={setSubgraph}
            />
          )}
          <GraphView
            graph={drawing.graph}
            sources={sources}
            versionId={v.id}
            tab={versionFormat(v) === "agent_bundle" ? "types" : "entities"}
            bundle={drawing.bundle}
            subgraph={subgraph}
          />
        </>
      ) : failed ? (
        <EmptyState
          icon={Shapes}
          title="Couldn’t load the ontology"
          text={errorText(failed)}
          action={
            <Button
              onClick={() =>
                void (loads.error ? loads.refetch() : version.refetch())
              }
            >
              Retry
            </Button>
          }
        />
      ) : (
        <SchemaSkeleton />
      )}
    </Page>
  );
}

/**
 * When the connectors behind a grantee's load were last synced, and what
 * keeps one from syncing: so a figure read here can be said as of then.
 * Nothing while none is named (a load of documents alone).
 */
function SourceFreshness({
  connectors,
}: {
  connectors: FoundryLoadConnector[] | undefined;
}) {
  if (!connectors?.length) return null;
  return (
    <ul className="on-freshness" aria-label="How fresh its data is">
      {connectors.map((c) => {
        const badge = freshnessBadge(c);
        return (
          <li key={c.connectorId}>
            <SourceLogo source={c.kind || ""} size={16} />
            <span className="on-freshness-name">{c.name}</span>
            {c.syncedAt ? (
              <RelativeTime
                className="on-freshness-when"
                value={c.syncedAt}
                prefix="synced "
              />
            ) : (
              <span className="on-freshness-when">not synced yet</span>
            )}
            {badge && (
              <StatusBadge
                size="sm"
                status={badge.status}
                label={badge.label}
              />
            )}
          </li>
        );
      })}
    </ul>
  );
}

function OntologyOverview() {
  const { id, role } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    { hash } = useLocation(),
    [params, setParams] = useSearchParams(),
    preview = usePreview();
  const setup = useOntologySetup(id, ontology);
  // `?new-load=1` (Load data where nothing is loaded yet) opens the Load
  // dialog once: the URL drops it, so Back and a refresh don't open it again.
  const [newLoad] = useState(() => params.has("new-load"));
  useEffect(() => {
    if (!params.has("new-load")) return;
    setParams(
      (p) => {
        const next = new URLSearchParams(p);
        next.delete("new-load");
        return next;
      },
      { replace: true },
    );
  }, [params, setParams]);
  const currentId = ontology.currentVersionId || "";
  const current = useQuery({
      ...ontologyQueries.version(id, o, currentId),
      enabled: !!currentId,
    }),
    versions = useQuery(ontologyQueries.versions(id, o)),
    // LiveLoad's, for the badge: a load looking people up says so.
    loads = useQuery(ontologyQueries.loads(id, o));
  const v = currentId ? current.data?.version : null;
  // The current load, and the question asked from its setup's Explore or
  // ask step: it stays shown above the schema once that ends the setup.
  const currentLoad = loads.data?.loads?.find((l) => l.current),
    [asked, setAsked] = useState<string | null>(null),
    ask = currentLoad && (
      <AskStart
        load={currentLoad}
        where="setup"
        asked={asked}
        onAsked={setAsked}
      />
    );
  const generation = useQuery({
    ...ontologyQueries.generation(id, o, v?.generationId || ""),
    enabled: !!v?.generationId,
  });
  const sources = useSources(
    generation.data?.generation?.tables,
    generation.isLoading,
  );
  // `?reload=<name>` (a subgraph row's Reload, the version page's link)
  // opens the header's Load dialog on Reload subgraphs, once the loads and
  // the current version are read.
  const reloadContext = useMemo(
    () =>
      loads.isSuccess && (!currentId || current.isSuccess)
        ? {
            canManage: canManage(role),
            load: currentLoad,
            offersLoad: loadOffered(v),
            live: liveRead(loads.data.loads),
          }
        : null,
    [loads.data, loads.isSuccess, current.isSuccess, currentId, v, role],
  );
  const reload = useReloadParam(reloadContext);
  // No current version: nothing to read by subgraph.
  const { drawing, subgraph, setSubgraph } = useDrawing(
    currentId ? v || undefined : null,
  );
  const list = versions.data?.versions || [];
  // #versions and #loads name sections that show once their lists, and the
  // setup and the graph above them, are in: scroll to them then.
  const settled =
    !!setup &&
    !versions.isPending &&
    !loads.isPending &&
    !(currentId && current.isPending);
  useEffect(() => {
    if (!hash || !settled || preview) return;
    // Two frames on: the graph takes its height from the frame it is drawn in.
    let frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() =>
        document
          .getElementById(decodeURIComponent(hash.slice(1)))
          ?.scrollIntoView({ block: "start" }),
      );
    });
    return () => cancelAnimationFrame(frame);
  }, [hash, settled]);
  // The newest version, when it is newer than the current one: a draft to review.
  const newest = list[0];
  const review =
    newest && !newest.isCurrent && (newest.version || 0) > (v?.version || 0)
      ? newest
      : undefined;
  const project = useQuery({
      ...projectsQuery(id),
      enabled: !!ontology.projectId,
    }).data?.find((p) => p.id === ontology.projectId),
    load = lastLoadBadge(ontology, liveRead(loads.data?.loads)),
    database =
      ontology.databaseName ||
      ontology.tenantId ||
      "Database not visible to you";
  return (
    <Page width={currentId ? "wide" : "narrow"}>
      <PageHeader
        className="on-overview-head"
        breadcrumbs={[{ label: "Ontologies", to: paths.ontologies() }]}
        title={ontologyName(ontology)}
        subtitle={`The types, links and rules drawn from your data, loaded into ${ontology.databaseName || "its database"}.`}
        meta={
          <>
            <span className="on-db-cell">
              <Database size={14} aria-hidden />
              <span>
                {database}
                {project && (
                  <small> · {project.displayName || project.slug}</small>
                )}
              </span>
            </span>
            <StatusBadge status={load.status} label={load.label} />
            {ontology.lastLoad?.finishedAt && (
              <RelativeTime
                value={ontology.lastLoad.finishedAt}
                prefix="Last load "
              />
            )}
            {ontology.createdAt && (
              <RelativeTime value={ontology.createdAt} prefix="Created " />
            )}
          </>
        }
        actions={
          <>
            <ButtonLink icon={FileText} to={paths.ontologyConnections(o)}>
              {plural(ontology.counts?.documents || 0, "document")}
            </ButtonLink>
            {v && (
              <LoadButton
                version={{ ...v, isCurrent: true }}
                variant="secondary"
                opened={newLoad}
                reload={reload}
              />
            )}
            {setup && setup.step !== "draft" && <GenerateButton />}
            <DeleteOntology />
          </>
        }
      />
      <div className="on-stack">
        <ArrivalNotes />
        {/* What the setup's open step shows, it shows there instead. */}
        {ontology.livePlan && setup && setup.step !== "draft" && (
          <PlanCallout plan={ontology.livePlan} />
        )}
        {setup?.step !== "draft" && <LiveGeneration />}
        {setup?.step !== "load" && <LiveLoad />}
        {v && setup?.step !== "load" && <NotLoaded version={v} />}
        {review && setup?.step !== "current" && (
          <ReadyToReview versionId={review.id} current={v} />
        )}
        {setup && setup.step !== "done" && (
          <SetupFlow
            setup={setup}
            current={v}
            database={`${database}${project ? ` · ${project.displayName || project.slug}` : ""}`}
            ask={ask}
          />
        )}
        {asked && setup?.step === "done" && (
          <Panel title="Ask about your data">{ask}</Panel>
        )}
        {/* Asking comes first: what the load asks a person to decide, after. */}
        <ReviewNotice key={o} />
        {current.data && <RefreshFailed query={current} />}
        {currentId && current.isPending ? (
          <SchemaSkeleton />
        ) : currentId && !current.data ? (
          <EmptyState
            icon={Shapes}
            title="Couldn’t load the ontology"
            text={errorText(current.error)}
            action={
              <Button onClick={() => void current.refetch()}>Retry</Button>
            }
          />
        ) : v && drawing ? (
          <section aria-labelledby="on-current-title">
            <div className="on-current-head">
              <h2 id="on-current-title">
                <Link to={paths.version(o, v.id)}>Version {v.version}</Link>
              </h2>
              <Tag tone="success">Current</Tag>
              <Tag>{formatLabel[versionFormat(v)]}</Tag>
              <span className="on-muted">
                {sourceLabel(v.source)}{" "}
                {v.createdAt && <RelativeTime value={v.createdAt} />}
              </span>
            </div>
            {drawing.bundle && (
              <SubgraphFilter
                layout={drawing.bundle.layout}
                value={subgraph}
                onChange={setSubgraph}
              />
            )}
            <GraphView
              graph={drawing.graph}
              sources={sources}
              versionId={v.id}
              tab={versionFormat(v) === "agent_bundle" ? "types" : "entities"}
              bundle={drawing.bundle}
              subgraph={subgraph}
            />
          </section>
        ) : (
          // No current version: its setup comes, not a schema.
          !setup && <SkeletonText lines={6} />
        )}
        <VersionsSection />
        <LoadsSection placed={settled} />
      </div>
    </Page>
  );
}
