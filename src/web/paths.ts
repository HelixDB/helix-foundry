// Every in-app URL is built through `paths`. Each area owns its helpers in
// areas/<area>/paths.ts; this file only merges them and keeps the core ones.
import { automationPaths } from "./areas/automations/paths";
import { dashboardPaths } from "./areas/dashboards/paths";
import { dataPaths } from "./areas/data/paths";
import { decisionsPaths } from "./areas/decisions/paths";
import { ontologyPaths } from "./areas/ontology/paths";
import { workspacePaths } from "./areas/workspace/paths";

export const paths = {
  home: () => "/",
  signIn: () => "/login",
  ...automationPaths,
  ...dashboardPaths,
  ...dataPaths,
  ...decisionsPaths,
  ...ontologyPaths,
  ...workspacePaths,
};
