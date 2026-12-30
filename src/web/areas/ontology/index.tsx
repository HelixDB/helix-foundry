// Ontology area: route components lazy-loaded by main.tsx.
import "./ontology.css";
import {
  Navigate,
  Route,
  Routes,
  useLocation,
  useParams,
} from "react-router-dom";
import { FOUNDER } from "../../../shared/deployment";
import { lazyFrom, ontologyPages } from "../../area-loaders";
import { paths } from "../../paths";
import { NotFound } from "../../shell/ErrorBoundary";
import { OpenOntology } from "./ontologies";
import { OntologyScope } from "./scope";

// The area's own module is its route tables and an ontology's scope: each
// page is loaded on its own (../../area-loaders.ts, which starts the one a
// URL opens with the app, and the likely ones once the browser is idle), so
// Ask, the home page, opens without the wizard, the plans or the loads. The
// Explorer and Ask have route tables of their own (ExploreRoutes,
// AskRoutes), still under the ontology's scope.
const OntologyHome = lazyFrom(ontologyPages.overview, "OntologyHome"),
  VersionPage = lazyFrom(ontologyPages.version, "VersionPage"),
  GeneratePage = lazyFrom(ontologyPages.generate, "GeneratePage"),
  GenerationPage = lazyFrom(ontologyPages.generation, "GenerationPage"),
  PlanPage = lazyFrom(ontologyPages.plan, "PlanPage"),
  LoadPage = lazyFrom(ontologyPages.loads, "LoadPage"),
  LoadRuleBreaksPage = lazyFrom(ontologyPages.ruleBreaks, "LoadRuleBreaksPage"),
  NewOntologyPage = lazyFrom(ontologyPages.wizard, "NewOntologyPage"),
  SampleTour = lazyFrom(ontologyPages.sample, "SampleTour"),
  ConnectionsPage = lazyFrom(ontologyPages.connections, "ConnectionsPage"),
  DocumentPage = lazyFrom(ontologyPages.document, "OntologyDocumentPage"),
  ExplorerPage = lazyFrom(ontologyPages.explorer, "ExplorerPage"),
  EntityPage = lazyFrom(ontologyPages.explorer, "OntologyEntityPage"),
  RecordsPage = lazyFrom(ontologyPages.records, "RecordsPage"),
  ReviewPage = lazyFrom(ontologyPages.review, "ReviewPage"),
  WorkflowsPage = lazyFrom(ontologyPages.usage, "WorkflowsPage"),
  WorkflowPage = lazyFrom(ontologyPages.usage, "WorkflowPage"),
  WorkflowRunPage = lazyFrom(ontologyPages.usage, "WorkflowRunPage"),
  // Founder's page brings the dock's conversation with it.
  AskPage = FOUNDER
    ? lazyFrom(ontologyPages.founder, "FounderPage")
    : lazyFrom(ontologyPages.analyst, "AskPage");

// /ontology/:ontologyId/versions/:versionId
function OntologyVersionPage() {
  const { versionId = "" } = useParams();
  return <VersionPage key={versionId} versionId={versionId} />;
}
// /ontology/:ontologyId/generations/:generationId
function OntologyGenerationPage() {
  const { generationId = "" } = useParams();
  return <GenerationPage key={generationId} generationId={generationId} />;
}
// /ontology/:ontologyId/plans/:planId
function OntologyPlanPage() {
  const { planId = "" } = useParams();
  return <PlanPage key={planId} planId={planId} />;
}
// /ontology/:ontologyId/loads/:loadId
function OntologyLoadPage() {
  const { loadId = "" } = useParams();
  return <LoadPage key={loadId} loadId={loadId} />;
}

// /ontology/:ontologyId/documents, the list before it was Connections:
// old links and emails keep their query (?status=).
function ToConnections() {
  const { ontologyId = "" } = useParams(),
    { search } = useLocation();
  return (
    <Navigate to={paths.ontologyConnections(ontologyId) + search} replace />
  );
}

// /ontology/:ontologyId/workflows/*, before use cases moved to the Usage
// page: old links (agents', the backend's before the rename) keep their
// query and hash.
function ToUsage() {
  const { pathname, search, hash } = useLocation();
  return (
    <Navigate
      to={
        pathname.replace(/^(\/ontology\/[^/]+)\/workflows/, "$1/usage") +
        search +
        hash
      }
      replace
    />
  );
}

// /ontology/:ontologyId/suggestions, before it was the Review page's
// Ontology tab: old links keep their query.
function ToReviewOntology() {
  const { ontologyId = "" } = useParams(),
    { search } = useLocation();
  const query = new URLSearchParams(search);
  query.set("tab", "ontology");
  return <Navigate to={`${paths.review(ontologyId)}?${query}`} replace />;
}

// /ontology/:ontologyId/loads/:loadId/rule-breaks
function OntologyLoadRuleBreaksPage() {
  const { loadId = "" } = useParams();
  return <LoadRuleBreaksPage key={loadId} loadId={loadId} />;
}

// /ontology/*: the Ontology area's route table (main.tsx delegates the whole
// prefix). Every page of an ontology runs inside its scope; the ontologies
// are the section's panel, and /ontology opens one's overview.
export function OntologyRoutes() {
  return (
    <Routes>
      <Route
        index
        element={<OpenOntology title="Ontologies" to={paths.ontology} />}
      />
      <Route path="new" element={<NewOntologyPage />} />
      <Route path="sample" element={<SampleTour />} />
      <Route path=":ontologyId" element={<OntologyScope />}>
        <Route index element={<OntologyHome />} />
        <Route path="versions/:versionId" element={<OntologyVersionPage />} />
        <Route path="generate" element={<GeneratePage />} />
        <Route
          path="generations/:generationId"
          element={<OntologyGenerationPage />}
        />
        <Route path="plans/:planId" element={<OntologyPlanPage />} />
        <Route path="loads/:loadId" element={<OntologyLoadPage />} />
        <Route
          path="loads/:loadId/rule-breaks"
          element={<OntologyLoadRuleBreaksPage />}
        />
        <Route path="connections" element={<ConnectionsPage />} />
        <Route path="documents" element={<ToConnections />} />
        <Route path="documents/:documentId" element={<DocumentPage />} />
        <Route path="suggestions" element={<ToReviewOntology />} />
        <Route path="review" element={<ReviewPage />} />
        <Route path="usage" element={<WorkflowsPage />} />
        <Route path="usage/:workflowId" element={<WorkflowPage />} />
        <Route
          path="usage/:workflowId/runs/:runId"
          element={<WorkflowRunPage />}
        />
        <Route path="workflows/*" element={<ToUsage />} />
        <Route path="*" element={<NotFound />} />
      </Route>
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}

// /explore/*: the Explorer's route table, opened from an ontology's row in
// the Ontologies panel: its database as a graph, its records and an
// entity's page, inside the ontology's scope. /explore opens an ontology's
// graph.
export function ExploreRoutes() {
  return (
    <Routes>
      <Route
        index
        element={<OpenOntology title="Explorer" to={paths.explore} reads />}
      />
      <Route path=":ontologyId" element={<OntologyScope />}>
        <Route index element={<ExplorerPage />} />
        <Route path="records" element={<RecordsPage />} />
        <Route path="entities/:entityId" element={<EntityPage />} />
        <Route path="*" element={<NotFound />} />
      </Route>
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}

// /ask/*: Ask's route table, a section of its own: questions about an
// ontology's load, inside its scope. /ask opens an ontology's, keeping the
// link's query (a Founder thread's `?chat=`). Where the build has Founder,
// it is Founder's page (a grantee's read-only); else the Analyst's.
export function AskRoutes() {
  return (
    <Routes>
      <Route
        index
        element={
          <OpenOntology
            title={FOUNDER ? "Founder" : "Analyst"}
            to={paths.ask}
            reads
            keepQuery
          />
        }
      />
      <Route path=":ontologyId" element={<OntologyScope />}>
        <Route index element={<AskPage />} />
        <Route path="*" element={<NotFound />} />
      </Route>
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}
