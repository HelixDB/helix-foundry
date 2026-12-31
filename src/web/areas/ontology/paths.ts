// Ontology area URLs, merged into `paths` (src/web/paths.ts). Owned by the
// ontology area; do not import ../../paths here (it imports this file). An
// ontology's own pages sit under /ontology/{ontologyId}; what reads its
// database has a section of its own: the Explorer under
// /explore/{ontologyId} and Ask under /ask/{ontologyId}.
import type {
  FoundryEventSourceMode,
  FoundryEventSourcePick,
  OntologyDocumentStatus,
} from "../../../shared/wfe";

/**
 * How a link (`?event_sources=<id>:structured,<id>:extraction`) writes the
 * mode an ontology reads an API source in; model.ts's startingEventSources
 * reads it back.
 */
export const EVENT_SOURCE_MODE_WORDS: Record<FoundryEventSourceMode, string> = {
  FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED: "structured",
  FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION: "extraction",
};

/** One API source and its mode, as a link writes them. */
const pick = (p: FoundryEventSourcePick) =>
  `${p.connectorId}:${EVENT_SOURCE_MODE_WORDS[p.mode]}`;

const enc = encodeURIComponent;
const at = (ontologyId: string) => "/ontology/" + enc(ontologyId),
  explorer = (ontologyId: string) => "/explore/" + enc(ontologyId);
export const ontologyPaths = {
  // The workspace's ontologies, and creating one.
  ontologies: () => "/ontology",
  // On its sources with only `source` chosen, for a new API source.
  newOntology: (source?: FoundryEventSourcePick) =>
    "/ontology/new" +
    (source
      ? "?" +
        new URLSearchParams({ step: "sources", add_event_source: pick(source) })
      : ""),
  // The sample company, step by step (a local install's).
  sampleTour: () => "/ontology/sample",
  // Its last step: connecting the user's own data.
  sampleOwnData: () => "/ontology/sample#own-data",
  // An ontology: its current version, drawn, then its schema versions and
  // data loads, each a section of the page.
  ontology: (ontologyId: string) => at(ontologyId),
  // The same, reading one subgraph of its current version.
  ontologySubgraph: (ontologyId: string, name: string) =>
    at(ontologyId) + "?subgraph=" + enc(name),
  versions: (ontologyId: string) => at(ontologyId) + "#versions",
  // A version; `tab` is one of its viewer's tabs, and `item` the item its
  // Edit tab opens ("type.Person").
  version: (ontologyId: string, id: string, tab?: string, item?: string) => {
    const q = new URLSearchParams();
    if (tab) q.set("tab", tab);
    if (item) q.set("item", item);
    return at(ontologyId) + "/versions/" + enc(id) + (q.size ? "?" + q : "");
  },
  // A version's Edit tab with a finding's Add this link open: its
  // fingerprint, the link to add, the set whose documents state it, and the
  // words to describe it with.
  addLink: (
    ontologyId: string,
    versionId: string,
    add: { fingerprint: string; link: string; setId: string; describe: string },
  ) => {
    const q = new URLSearchParams({
      tab: "edit",
      fill: add.fingerprint,
      link: add.link,
      set: add.setId,
      describe: add.describe,
    });
    return at(ontologyId) + "/versions/" + enc(versionId) + "?" + q;
  },
  // A version's split editor (its Subgraphs tab, `split=edit`), with the
  // agent's split proposal to start from when one is named (`proposal`, a
  // planning generation of kind split).
  splitEditor: (ontologyId: string, versionId: string, proposalId?: string) => {
    const q = new URLSearchParams({ tab: "subgraphs", split: "edit" });
    if (proposalId) q.set("proposal", proposalId);
    return at(ontologyId) + "/versions/" + enc(versionId) + "?" + q;
  },
  // A generation: a draft's progress, or why it failed. Its list is the
  // versions' section.
  generation: (ontologyId: string, id: string) =>
    at(ontologyId) + "/generations/" + enc(id),
  // A subgraph plan: proposed, running, holding or ended.
  plan: (ontologyId: string, id: string) =>
    at(ontologyId) + "/plans/" + enc(id),
  // The generate form, prefilled from an earlier generation's goal ("" for
  // none; the current version's generation's when left out), connectors
  // (none for an empty list; every synced one when left out),
  // API sources with their modes (none for an empty list; the current
  // version's generation's when left out), one more API source read beside
  // those (`addEventSource`) and document sets; and, where
  // the deployment drafts subgraphs, the mode to open on (One draft when
  // left out) with the subgraph a redraft starts on.
  generate: (
    ontologyId: string,
    prefill?: {
      goal?: string;
      connectorIds?: string[];
      eventSources?: FoundryEventSourcePick[];
      addEventSource?: FoundryEventSourcePick;
      documentSetIds?: string[];
      mode?: "plan" | "add" | "redraft";
      subgraph?: string;
    },
  ) => {
    const q = new URLSearchParams();
    if (prefill?.mode) q.set("mode", prefill.mode);
    if (prefill?.subgraph) q.set("subgraph", prefill.subgraph);
    if (prefill?.goal !== undefined) q.set("goal", prefill.goal);
    if (prefill?.connectorIds)
      q.set("connectors", prefill.connectorIds.join(","));
    if (prefill?.eventSources)
      q.set("event_sources", prefill.eventSources.map(pick).join(","));
    if (prefill?.addEventSource)
      q.set("add_event_source", pick(prefill.addEventSource));
    if (prefill?.documentSetIds)
      q.set("sets", prefill.documentSetIds.join(","));
    return at(ontologyId) + "/generate" + (q.size ? "?" + q : "");
  },
  // Loads of the ontology's database (the overview's section), the overview
  // with its Load dialog open, and one of them.
  loads: (ontologyId: string) => at(ontologyId) + "#loads",
  newLoad: (ontologyId: string) => at(ontologyId) + "?new-load=1",
  // The overview with its Load dialog open on Reload subgraphs, `subgraph`
  // ticked (owners and admins, when the current load carries it; anyone
  // else lands on the overview's loads).
  reloadSubgraph: (ontologyId: string, subgraph: string) =>
    at(ontologyId) + "?reload=" + enc(subgraph) + "#loads",
  load: (ontologyId: string, id: string) =>
    at(ontologyId) + "/loads/" + enc(id),
  // What a load's version's constraints found in it: one constraint's
  // breaks, from the record `key` (an Ask citation's).
  loadRuleBreaks: (
    ontologyId: string,
    id: string,
    constraint?: string,
    key?: string,
  ) =>
    at(ontologyId) +
    "/loads/" +
    enc(id) +
    "/rule-breaks" +
    (constraint ? "?constraint=" + enc(constraint) : "") +
    (constraint && key ? "&key=" + enc(key) : ""),
  // What the ontology reads: the connections its current version maps, the
  // document sets it reads and their documents, filtered to those its
  // current load holds as `status` says; then one document (its page sits
  // under Connections, at /documents/{id}): `tab` is one of its page's tabs,
  // and `span` a span of one of its sections (UTF-8 byte offsets into the
  // section's text) the page marks and opens on.
  ontologyConnections: (ontologyId: string, status?: OntologyDocumentStatus) =>
    at(ontologyId) + "/connections" + (status ? "?status=" + enc(status) : ""),
  document: (
    ontologyId: string,
    id: string,
    tab?: string,
    span?: { section: number; start: number; end: number },
  ) =>
    at(ontologyId) +
    "/documents/" +
    enc(id) +
    (tab ? "?tab=" + enc(tab) : "") +
    (span ? `#s${span.section}-${span.start}-${span.end}` : ""),
  // What needs a person: on Facts (the default), every open review of its
  // current load, the decisions writing the most facts first, with a random
  // slice that measures precision; on Ontology, what audits of its current
  // load found its ontology and mappings lack.
  review: (ontologyId: string, tab?: "ontology") =>
    at(ontologyId) + "/review" + (tab ? "?tab=" + tab : ""),
  // Its Usage page (its use cases: an agent's task), one use case, and one
  // of its runs: what the agent read and wrote between its request and its
  // answer.
  workflows: (ontologyId: string) => at(ontologyId) + "/usage",
  workflow: (ontologyId: string, workflowId: string) =>
    at(ontologyId) + "/usage/" + enc(workflowId),
  workflowRun: (ontologyId: string, workflowId: string, runId: string) =>
    at(ontologyId) + "/usage/" + enc(workflowId) + "/runs/" + enc(runId),
  // The database's graph explorer, selecting a node by its database id.
  explore: (ontologyId: string, node?: number) =>
    explorer(ontologyId) + (node === undefined ? "" : "?node=" + node),
  // Its records by type, opening on `type`; the page keeps its view in the
  // query string (areas/records/model.ts readView).
  records: (ontologyId: string, type?: string) =>
    explorer(ontologyId) + "/records" + (type ? "?type=" + enc(type) : ""),
  // Questions about a load: a thread, or a new one, optionally about one
  // entity (its entity id); `new` opens the new thread where a narrow screen
  // would show the threads. The page keeps `?load=` as the other views do.
  // On Founder's page (founder-page.tsx), `chat` is one of Founder's
  // threads, `thread` an Analyst thread read only, and `about` a name a new
  // chat's message starts with. On the Analyst's page, `subgraph` preselects
  // asking only that subgraph of a version with subgraphs (a name the load's
  // version lacks is dropped); Founder's page ignores it, as the Analyst's
  // ignores `about`.
  ask: (
    ontologyId: string,
    view?: {
      thread?: string;
      chat?: string;
      focus?: string;
      about?: string;
      subgraph?: string;
      new?: boolean;
    },
  ) => {
    const q = new URLSearchParams();
    if (view?.thread) q.set("thread", view.thread);
    if (view?.chat) q.set("chat", view.chat);
    if (view?.focus) q.set("focus", view.focus);
    if (view?.about) q.set("about", view.about);
    if (view?.subgraph) q.set("subgraph", view.subgraph);
    if (view?.new) q.set("new", "1");
    return "/ask/" + enc(ontologyId) + (q.size ? "?" + q : "");
  },
  // One entity of the ontology, in the Explorer.
  entity: (ontologyId: string, id: string, tab?: string) =>
    explorer(ontologyId) +
    "/entities/" +
    enc(id) +
    (tab ? "?tab=" + enc(tab) : ""),
};
