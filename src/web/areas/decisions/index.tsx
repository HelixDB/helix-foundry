// Decisions area: what an ontology's findings runs published (insights,
// changes, decisions, leads and emerging patterns), each with a proof of
// recorded, replayable reads, lazy-loaded by main.tsx's route table under
// /decisions, inside the ontology's scope.
import { Route, Routes } from "react-router-dom";
import { Scale } from "lucide-react";
import { EmptyState, Page, PageHeader } from "../../kit";
import { NotFound } from "../../shell/ErrorBoundary";
import { OpenOntology } from "../ontology/ontologies";
import { OntologyPicker, OntologyScope, useOntology } from "../ontology/scope";
import { decisionsPaths as paths } from "./paths";

export function DecisionsRoutes() {
  return (
    <Routes>
      <Route
        index
        element={
          <OpenOntology
            title="Decisions"
            to={(o) => paths.ontologyDecisions(o)}
            reads
          />
        }
      />
      <Route path=":ontologyId" element={<OntologyScope />}>
        <Route index element={<DecisionsPage />} />
        <Route path=":fingerprint" element={<DecisionsPage />} />
        <Route path="*" element={<NotFound />} />
      </Route>
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}

function DecisionsPage() {
  const { id } = useOntology();
  return (
    <Page>
      <PageHeader
        title="Decisions"
        actions={
          <OntologyPicker
            ontologyId={id}
            to={(o) => paths.ontologyDecisions(o)}
          />
        }
      />
      <EmptyState
        icon={Scale}
        title="Decisions are on their way"
        text="What this ontology's findings runs publish shows here."
      />
    </Page>
  );
}
