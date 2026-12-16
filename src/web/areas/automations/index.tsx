// Automations area: a person's graphs of steps Foundry runs as them when a
// schedule or an event fires (backend/automation), lazy-loaded by main.tsx's
// route table under /agents: a new one (Founder's conversation, or a
// template's draft on the canvas), which /agents opens, and an agent on its
// full-page canvas, its runs coloured there. The agents and their runs are
// listed in the sidebar (sidebar.tsx), the workspace's runs of the last
// days in Settings › Observability (runs-overview.tsx). Every member sees
// every automation; what each may do the WFE says per automation.
import "./automations.css";
import { Navigate, Route, Routes, useLocation } from "react-router-dom";
import { AutomationPage } from "./editor";
import { NewAutomationPage } from "./new";
import { automationPaths as paths } from "./paths";

export function AutomationsRoutes() {
  return (
    <Routes>
      <Route index element={<ToNew />} />
      <Route path="new" element={<NewAutomationPage />} />
      <Route path=":automationId" element={<AutomationPage />} />
      <Route path=":automationId/runs/:runId" element={<AutomationPage />} />
    </Routes>
  );
}

/** /agents: the new agent's page, keeping the link's query, Back skipping it. */
function ToNew() {
  const { search } = useLocation();
  return <Navigate to={paths.newAutomation() + search} replace />;
}
