import type { MockRoute } from "../http";
import { config, onConfig, onReset } from "../state";
import { accessRoutes, directoryRoutes, guarded } from "./access";
import { agentRoutes, whileOn } from "./agent";
import { agentHostRoutes } from "./agent-hosts";
import { aiRoutes } from "./ai";
import { answerSettingsRoutes } from "./answer-settings";
import { auditRoutes, audited } from "./audit";
import { authRoutes } from "./auth";
import { automationRoutes } from "./automations";
import { automationSuggestionRoutes } from "./automation-suggestions";
import { billingRoutes, planned } from "./billing";
import { companyResearchRoutes } from "./company-research";
import { dataRoutes } from "./data";
import { dashboardRoutes } from "./dashboards";
import { databaseRoutes } from "./databases";
import { documentRoutes } from "./documents";
import { enrichmentRoutes } from "./enrichment";
import { eventSourceRoutes } from "./event-sources";
import { feedbackRoutes } from "./feedback";
import { reviewCardRoutes } from "./review-cards";
import { reviewRoutes } from "./reviews";
import { roled, roleRoutes } from "./roles";
import { signInRoutes } from "./sign-ins";
import { partnerAppRoutes } from "./partner-apps";
import { relayRoutes } from "./relay";
import { slackRoutes } from "./slack";
import { gmailRoutes } from "./gmail";
import { gmailDraftRoutes } from "./gmail-drafts";
import { loadRoutes } from "./loads";
import { ontologiesRoutes } from "./ontologies";
import { ontologyRoutes } from "./ontology";
import { ontologyPlanRoutes } from "./ontology-plans";
import { questionRoutes } from "./questions";
import { suggestionRoutes } from "./suggestions";
import { usageRoutes } from "./usage";
import { workflowRoutes } from "./workflows";
import { workspaceRoutes } from "./workspaces";
// Last: it seeds through the areas above, once they are all read.
import { seedReloadFixture, seedSubgraphFixture } from "../fixtures/subgraphs";

// A seed that spans areas runs after every area's own reset, which the
// imports above registered: "Contracts by area" is an ontology, its
// database and its versions (../fixtures/subgraphs.ts).
onReset(() => {
  if (process.env.MOCK_SUBGRAPH_FIXTURES) seedSubgraphFixture();
});
onConfig(() => {
  const seeds = config as {
    subgraphFixture?: boolean;
    reloadFixture?: boolean;
  };
  if (seeds.reloadFixture) seedReloadFixture();
  else if (seeds.subgraphFixture) seedSubgraphFixture();
});

// Every WFE route the mock serves. An area adds a module next to these
// (e.g. ./connectors.ts exporting connectorRoutes) and spreads it in here.
// Each route must also be on the /papi allowlist to be reachable from the app.
// Foundry's routes run source grants' access check first (./access.ts), then
// Settings › Roles' (./roles.ts), then the workspace's plan's
// (./billing.ts), and the changes ./audit.ts records are written to the
// audit log once they succeed.
export const routes: MockRoute[] = [
  ...authRoutes,
  ...feedbackRoutes,
  ...workspaceRoutes,
  ...billingRoutes,
  ...usageRoutes,
  ...auditRoutes,
  ...dataRoutes,
  ...signInRoutes,
  ...eventSourceRoutes,
  ...ontologiesRoutes,
  ...ontologyRoutes,
  ...ontologyPlanRoutes,
  ...companyResearchRoutes,
  ...documentRoutes,
  ...reviewRoutes,
  ...reviewCardRoutes,
  ...suggestionRoutes,
  ...workflowRoutes,
  ...loadRoutes,
  ...enrichmentRoutes,
  ...aiRoutes,
  ...answerSettingsRoutes,
  ...roleRoutes,
  ...questionRoutes,
  ...whileOn([...agentRoutes, ...agentHostRoutes]),
  ...dashboardRoutes,
  ...automationRoutes,
  ...automationSuggestionRoutes,
  ...databaseRoutes,
  ...accessRoutes,
  ...directoryRoutes,
  ...slackRoutes,
  ...gmailRoutes,
  ...gmailDraftRoutes,
  ...relayRoutes,
  ...partnerAppRoutes,
].map((route) => audited(guarded(roled(planned(route)))));
