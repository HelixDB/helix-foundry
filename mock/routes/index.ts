import type { MockRoute } from "../http";
import { accessRoutes, directoryRoutes, guarded } from "./access";
import { agentRoutes, whileOn } from "./agent";
import { agentHostRoutes } from "./agent-hosts";
import { aiRoutes } from "./ai";
import { answerSettingsRoutes } from "./answer-settings";
import { auditRoutes, audited } from "./audit";
import { authRoutes } from "./auth";
import { automationRoutes } from "./automations";
import { automationSuggestionRoutes } from "./automation-suggestions";
import { billingRoutes } from "./billing";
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
import { loadRoutes } from "./loads";
import { ontologiesRoutes } from "./ontologies";
import { ontologyRoutes } from "./ontology";
import { questionRoutes } from "./questions";
import { suggestionRoutes } from "./suggestions";
import { teamRoutes } from "./team";
import { usageRoutes } from "./usage";
import { workflowRoutes } from "./workflows";
import { workspaceRoutes } from "./workspaces";

// Every WFE route the mock serves. An area adds a module next to these
// (e.g. ./connectors.ts exporting connectorRoutes) and spreads it in here.
// Each route must also be on the /papi allowlist to be reachable from the app.
// Foundry's routes run source grants' access check first (./access.ts), then
// Settings › Roles' (./roles.ts), and the changes ./audit.ts records are
// written to the audit log once they succeed.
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
  ...relayRoutes,
  ...partnerAppRoutes,
  ...teamRoutes,
].map((route) => audited(guarded(roled(route))));
