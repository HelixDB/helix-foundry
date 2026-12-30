import { useEffect, useMemo, useState } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { FolderOpen, Shapes } from "lucide-react";
import type {
  OntologyEdit,
  OntologyGeneration,
  OntologyVersion,
} from "../../../shared/wfe";
import { ApiError, errorText } from "../../api";
import {
  ButtonLink,
  EmptyState,
  Page,
  PageHeader,
  RelativeTime,
  StatusBadge,
  TabPanel,
  Tabs,
  Tag,
  usePreview,
  useTabParam,
  type TabItem,
} from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { documentSetQueries } from "../documents/documents-api";
import { andList } from "../documents/model";
import { formatLabel, versionFormat } from "./format";
import { AgentEdit, type RevisionRun, type TryBase } from "./version-edit";
import { GraphView } from "./graph";
import {
  agentGraph,
  foundryGraph,
  generationKind,
  generationTitle,
  readAgentBundle,
  revisionKind,
  readFoundry,
  scopeNames,
  scopeReads,
  scopeReadsText,
  sourceMatrix,
  type AgentBundle,
  type FoundryView,
  type Graph,
} from "./model";
import { LoadButton } from "./loads";
import { MakeCurrent, sourceLabel } from "./parts";
import { isLive, ontologyQueries } from "./queries";
import { ontologyName, useOntology } from "./scope";
import { useSources, type Sources } from "./sources";
import { SchemaSkeleton } from "./suggested-ontology";
import {
  canStage,
  draftStorageKey,
  isStaged,
  parsePlanDraft,
  storeDraft,
  type PlanDraft,
  type SplitRun,
} from "./split-model";
import * as subgraphs from "./subgraphs";
import { SubgraphFilter, useSubgraphParam } from "./use-subgraph";
import { VersionChanges } from "./version-changes";
import { comparedWith, type ComparedWith } from "./version-changes-model";
import {
  AgentLinks,
  AgentMappings,
  AgentQuestions,
  AgentRules,
  AgentSources,
  AgentSummary,
  AgentToml,
  AgentTypes,
  ParseProblem,
} from "./version-agent";
import {
  FoundryConstraints,
  FoundryEntities,
  FoundryJson,
  FoundryRelationships,
  FoundryRules,
} from "./version-foundry";
import { VersionSubgraphs } from "./version-subgraphs";

// /ontology/:ontologyId/versions/:versionId: one version, read-only, in its
// own format, with the document sets it reads (its scope) by name.
// Both formats open on the graph; the other tabs list what it defines. A
// version split into subgraphs reads through `?subgraph=` on every tab but
// the raw TOML: one subgraph's types, links, mappings and rules, or all.

export type Read =
  | { format: "agent_bundle"; bundle: AgentBundle }
  | { format: "foundry_v1"; view: FoundryView; graph: Graph };

export function read(v: OntologyVersion): Read {
  if (versionFormat(v) === "agent_bundle")
    return { format: "agent_bundle", bundle: readAgentBundle(v.definition) };
  const view = readFoundry(v.definition);
  return { format: "foundry_v1", view, graph: foundryGraph(view) };
}

/**
 * A version's tabs. `shown` is its bundle as the chosen subgraph shows it,
 * so the counts follow the filter. Subgraphs is there for a split version,
 * and for a whole one only when it can be split (`splitAvailable`): until
 * then a version without subgraphs has the tabs it always had.
 */
export function tabsOf(
  r: Read,
  shown?: AgentBundle,
  splitAvailable = false,
): TabItem[] {
  if (r.format === "foundry_v1")
    return [
      { id: "graph", label: "Graph" },
      { id: "entities", label: "Entities", count: r.view.entities.length },
      {
        id: "relationships",
        label: "Relationships",
        count: r.view.relationships.length,
      },
      { id: "rules", label: "Rules", count: r.view.rules.length },
      {
        id: "constraints",
        label: "Constraints",
        count: r.view.constraints.length,
      },
      { id: "definition", label: "Definition" },
    ];
  const bundle = shown ?? r.bundle,
    { layout } = r.bundle;
  const o = bundle.ontology.ok ? bundle.ontology.value : undefined,
    m = bundle.mappings.ok ? bundle.mappings.value : undefined,
    routes = bundle.routes.ok ? bundle.routes.value : undefined;
  return [
    { id: "graph", label: "Graph" },
    { id: "types", label: "Types", count: o?.types.length },
    { id: "links", label: "Links", count: o?.links.length },
    { id: "mappings", label: "Mappings", count: m?.length },
    {
      id: "sources",
      label: "Sources",
      count: o && m && routes && sourceMatrix(o, m, routes).columns.length,
    },
    {
      id: "rules",
      label: "Rules",
      count: o && o.rules.length + o.constraints.length + o.relations.length,
    },
    { id: "questions", label: "Questions", count: r.bundle.questions.length },
    ...(layout.kind === "split"
      ? [
          {
            id: "subgraphs",
            label: "Subgraphs",
            count: layout.subgraphs.length,
          },
        ]
      : splitAvailable
        ? [{ id: "subgraphs", label: "Subgraphs" }]
        : []),
    { id: "toml", label: "TOML" },
    { id: "edit", label: "Edit" },
  ];
}

export function VersionPage({ versionId }: { versionId: string }) {
  const { id } = useWorkspace(),
    { id: o, ontology } = useOntology();
  const version = useQuery(ontologyQueries.version(id, o, versionId));
  // The tables its generation drafted from name its agent sources.
  const generationId = version.data?.version?.generationId || "";
  const generation = useQuery({
    ...ontologyQueries.generation(id, o, generationId),
    enabled: !!generationId,
  });
  const sources = useSources(generation.data?.generation?.tables);
  const sets = useQuery(documentSetQueries.list(id));
  // Make current and load (the Edit tab's Save as version) lands here with
  // the load dialog open; the history entry forgets it once read.
  const location = useLocation(),
    navigate = useNavigate();
  const openLoad =
    (location.state as { openLoad?: boolean } | null)?.openLoad === true;
  useEffect(() => {
    if (openLoad)
      navigate(location.pathname + location.search, {
        replace: true,
        state: null,
      });
  }, [openLoad]);
  // Its generation's title, once loaded, when it has one or a goal; a
  // revision's links as its edits, or as its split. A subgraph plan's step
  // is named by its title, and links to its plan too.
  const drafted = generation.data?.generation,
    revised =
      !!drafted &&
      (generationKind(drafted) === "preview" ||
        generationKind(drafted) === "save"),
    planId = drafted?.planStep?.planId || "";
  const generationName =
    generation.data?.generation && !revised
      ? generationTitle(generation.data.generation, "")
      : "";
  const crumbs = [
    { label: "Ontologies", to: paths.ontologies() },
    { label: ontologyName(ontology), to: paths.ontology(o) },
    { label: "Schema versions", to: paths.versions(o) },
  ];
  const v = version.data?.version;
  const r = useMemo(() => (v ? read(v) : undefined), [v]);
  // The subgraph `?subgraph=` names, once the version is read: only a split
  // agent draft has any.
  const [subgraph, setSubgraph] = useSubgraphParam(
    r && (r.format === "agent_bundle" ? r.bundle.layout : { kind: "whole" }),
  );
  const shown = useMemo(
    () =>
      r?.format === "agent_bundle"
        ? subgraphs.viewBundle(r.bundle, subgraph)
        : undefined,
    [r, subgraph],
  );
  if (version.isPending)
    return (
      <Page>
        <PageHeader
          breadcrumbs={crumbs}
          eyebrow="Ontology version"
          loading={{ meta: true, actions: true }}
        />
        <SchemaSkeleton />
      </Page>
    );
  if (!v || !r)
    return (
      <Page>
        <PageHeader breadcrumbs={crumbs} title="Version unavailable" />
        <EmptyState
          icon={Shapes}
          title={
            version.error instanceof ApiError && version.error.status === 404
              ? "This version doesn’t exist in this ontology"
              : "Couldn’t load this version"
          }
          text={errorText(version.error)}
          action={<ButtonLink to={paths.versions(o)}>All versions</ButtonLink>}
        />
      </Page>
    );
  // The WFE's current pointer, as loaded: set-current compares against it.
  const currentId = ontology.currentVersionId || "";
  const isCurrent = currentId === v.id;
  const against = comparedWith(v.id, currentId, generation.data?.generation);
  const title = `Version ${v.version ?? "?"}`;
  // Which sets of its scope an agent draft's routes read.
  const reads = scopeReads(
    v.documentSetIds || [],
    r.format === "agent_bundle" && r.bundle.routes.ok
      ? r.bundle.routes.value
      : [],
  );
  return (
    <Page className="on-tabbed">
      <PageHeader
        breadcrumbs={[...crumbs, { label: title }]}
        eyebrow="Ontology version"
        title={title}
        meta={
          <>
            {isCurrent ? (
              <StatusBadge status="succeeded" label="Current" />
            ) : (
              <StatusBadge status="draft" label="Not current" />
            )}
            <Tag>{formatLabel[r.format]}</Tag>
            <span>
              {sourceLabel(v.source)}{" "}
              {v.createdAt && <RelativeTime value={v.createdAt} />}
            </span>
            {sets.data && (
              <Tag icon={FolderOpen}>
                {r.format === "agent_bundle" && r.bundle.routes.ok ? (
                  // An agent draft reads the sets its routes name: the rest
                  // of what it was given, its loads only store.
                  <span
                    title={
                      reads.unread.length
                        ? `Its loads read these for facts. They store ${andList(scopeNames(reads.unread, sets.data))} without reading ${reads.unread.length === 1 ? "it" : "them"}: no route of its mappings names ${reads.unread.length === 1 ? "that set" : "those sets"}.`
                        : "The document sets its loads read"
                    }
                  >
                    {scopeReadsText(reads, (ids) => scopeNames(ids, sets.data))}
                  </span>
                ) : (
                  <span title="The document sets its loads read">
                    {v.documentSetIds?.length
                      ? `Reads ${andList(scopeNames(v.documentSetIds, sets.data))}`
                      : "Reads no documents"}
                  </span>
                )}
              </Tag>
            )}
            {planId && (
              <Link to={paths.plan(o, planId)} className="on-link">
                Its subgraph plan
              </Link>
            )}
            {v.generationId &&
              (generationName ? (
                <span>
                  For{" "}
                  <Link
                    to={paths.generation(o, v.generationId)}
                    className="on-link"
                    title="See its generation"
                  >
                    {generationName}
                  </Link>
                </span>
              ) : (
                <Link to={paths.generation(o, v.generationId)}>
                  {revised
                    ? revisionKind(generation.data!.generation!) === "split"
                      ? "See its split"
                      : "See its edits"
                    : "See its generation"}
                </Link>
              ))}
          </>
        }
        actions={
          <>
            <MakeCurrent version={v} currentId={currentId} />
            <LoadButton
              key={v.id}
              version={{ ...v, isCurrent }}
              opened={openLoad}
            />
          </>
        }
        tabs={
          <Tabs
            label="Version"
            items={tabsOf(r, shown, v.splitAvailable === true)}
          />
        }
      />
      <VersionTabs
        key={v.id}
        r={r}
        v={v}
        sources={sources}
        shown={shown}
        subgraph={subgraph}
        setSubgraph={setSubgraph}
        against={against}
        generation={generation.data?.generation}
        drafting={!!generationId && generation.isPending}
      />
    </Page>
  );
}

function VersionTabs({
  r,
  v,
  sources,
  against,
  shown,
  subgraph,
  setSubgraph,
  generation,
  drafting,
}: {
  r: Read;
  v: OntologyVersion;
  // The generation that made the version, once read.
  generation?: OntologyGeneration | null;
  // It is being read.
  drafting: boolean;
  sources: Sources;
  against?: ComparedWith;
  // An agent draft as the chosen subgraph shows it; the draft itself for all.
  shown: AgentBundle | undefined;
  subgraph: subgraphs.SubgraphName | null;
  setSubgraph: (name: subgraphs.SubgraphName | null) => void;
}) {
  const { id: ws, role } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient(),
    preview = usePreview();
  // This owner stays mounted when a tab panel is hidden, so the staged
  // edits, a running revision and the base of a staged Enrich people try
  // outlive the Edit tab. The version key resets them when the user opens
  // another immutable version.
  const [edits, setEdits] = useState<OntologyEdit[]>([]);
  const [run, setRun] = useState<RevisionRun | null>(null);
  const [tryBase, setTryBase] = useState<TryBase | null>(null);
  // Likewise the split being edited on the Subgraphs tab and its Check or
  // Create. One revision carries edits or a split, so each tab holds its
  // Create back while the other has something staged.
  // The split also outlives a reload: this tab keeps it (sessionStorage)
  // until its Create is sent or it is discarded, read back without trust.
  const stageable = r.format === "agent_bundle" && canStage(v, canManage(role)),
    draftKey = draftStorageKey(ws, v.id);
  const [draft, setDraft] = useState<PlanDraft | null>(() => {
    if (!stageable || r.format !== "agent_bundle") return null;
    try {
      return parsePlanDraft(sessionStorage.getItem(draftKey), r.bundle);
    } catch {
      // No storage: the draft lasts as long as the page.
      return null;
    }
  });
  const [splitRun, setSplitRun] = useState<SplitRun | null>(null);
  // The split's Check or Create, read here rather than in the editor, so it
  // ends the draft whichever tab is open when it ends.
  const splitQuery = useQuery({
    ...ontologyQueries.generation(ws, o, splitRun?.id || ""),
    enabled: !!splitRun,
  });
  const splitGen = splitRun ? splitQuery.data?.generation : undefined;
  // A Create sent and not refused: the version holds the split, or soon
  // will, so neither a reload nor a return to this page brings it back.
  const creating =
    splitGen?.revision?.dryRun === false &&
    (isLive(splitGen) || !!splitGen.resultVersionId);
  useEffect(() => {
    if (!splitGen || isLive(splitGen)) return;
    void qc.invalidateQueries({
      queryKey: ontologyQueries.versions(ws, o).queryKey,
    });
    void qc.invalidateQueries({
      queryKey: ontologyQueries.generations(ws, o).queryKey,
    });
    // The version holds the split now: nothing is left staged.
    if (creating) setDraft(null);
  }, [splitGen?.status, splitGen?.id]);
  // A split counts as staged only while this viewer can still make it: one
  // on a version that can no longer be split is dropped, so the Edit tab is
  // never blocked by a draft no tab can discard.
  useEffect(() => {
    if (stageable) return;
    setDraft(null);
    setSplitRun(null);
  }, [stageable]);
  const splitStaged =
    stageable &&
    r.format === "agent_bundle" &&
    !!draft &&
    isStaged(draft, r.bundle);
  // Kept while it is staged; cleared once its Create is sent or it is
  // discarded, and, unread, on a version this viewer can't split (splitting
  // went off). A refused Create keeps it again.
  useEffect(() => {
    if (preview) return;
    try {
      if (splitStaged && !creating)
        sessionStorage.setItem(draftKey, storeDraft(draft));
      else sessionStorage.removeItem(draftKey);
    } catch {
      // Storage blocked or full: the page works without it.
    }
  }, [draft, splitStaged, creating]);
  const items = tabsOf(r, shown, v.splitAvailable === true);
  const [tab, setTab] = useTabParam(items.map((t) => t.id));
  const graph = useMemo(() => (shown ? agentGraph(shown) : undefined), [shown]);
  // The Graph tab draws a split draft by subgraph from all of it.
  const whole = useMemo(
    () =>
      r.format !== "agent_bundle" || shown === r.bundle
        ? graph
        : agentGraph(r.bundle),
    [r, shown, graph],
  );
  if (r.format === "foundry_v1")
    return (
      <>
        <TabPanel id="graph" value={tab}>
          <VersionChanges version={v} against={against} pending={drafting} />
          <GraphView
            graph={r.graph}
            sources={sources}
            versionId={v.id}
            tab="entities"
          />
        </TabPanel>
        <TabPanel id="entities" value={tab}>
          <FoundryEntities view={r.view} sources={sources} />
        </TabPanel>
        <TabPanel id="relationships" value={tab}>
          <FoundryRelationships view={r.view} />
        </TabPanel>
        <TabPanel id="rules" value={tab}>
          <FoundryRules view={r.view} />
        </TabPanel>
        <TabPanel id="constraints" value={tab}>
          <FoundryConstraints view={r.view} />
        </TabPanel>
        <TabPanel id="definition" value={tab}>
          <FoundryJson definition={v.definition || {}} />
        </TabPanel>
      </>
    );
  // The tabs read the draft through the chosen subgraph; the raw files and
  // the Edit tab's items are the whole draft's.
  const { bundle } = r;
  if (!shown || !graph || !whole) return null;
  return (
    <>
      {tab !== "toml" && tab !== "subgraphs" && (
        <SubgraphFilter
          layout={bundle.layout}
          value={subgraph}
          onChange={setSubgraph}
        />
      )}
      <TabPanel id="graph" value={tab}>
        <AgentSummary bundle={bundle} onQuestions={() => setTab("questions")} />
        <VersionChanges version={v} against={against} pending={drafting} />
        {bundle.ontology.ok ? (
          <GraphView
            graph={whole}
            sources={sources}
            versionId={v.id}
            tab="types"
            bundle={bundle}
            subgraph={subgraph}
          />
        ) : (
          <ParseProblem file="ontology.toml" error={bundle.ontology.error} />
        )}
      </TabPanel>
      <TabPanel id="types" value={tab}>
        <AgentTypes
          bundle={shown}
          graph={graph}
          sources={sources}
          versionId={v.id}
        />
      </TabPanel>
      <TabPanel id="links" value={tab}>
        <AgentLinks bundle={shown} />
      </TabPanel>
      <TabPanel id="mappings" value={tab}>
        <AgentMappings bundle={shown} sources={sources} />
      </TabPanel>
      <TabPanel id="sources" value={tab}>
        <AgentSources bundle={shown} sources={sources} />
      </TabPanel>
      <TabPanel id="rules" value={tab}>
        <AgentRules bundle={shown} evidenceWithheld={v.evidenceWithheld} />
      </TabPanel>
      <TabPanel id="questions" value={tab}>
        <AgentQuestions bundle={shown} sources={sources} />
      </TabPanel>
      <TabPanel id="subgraphs" value={tab}>
        <VersionSubgraphs
          bundle={bundle}
          canSplit={canManage(role)}
          version={v}
          generation={generation}
          split={
            stageable
              ? {
                  sources,
                  draft,
                  setDraft,
                  run: splitRun,
                  setRun: setSplitRun,
                  editsStaged: edits.length > 0,
                }
              : undefined
          }
        />
      </TabPanel>
      <TabPanel id="edit" value={tab}>
        <AgentEdit
          bundle={bundle}
          version={v}
          edits={edits}
          setEdits={setEdits}
          run={run}
          setRun={setRun}
          tryBase={tryBase}
          setTryBase={setTryBase}
          splitStaged={splitStaged}
          subgraph={subgraph}
        />
      </TabPanel>
      <TabPanel id="toml" value={tab}>
        <AgentToml bundle={bundle} />
      </TabPanel>
    </>
  );
}
