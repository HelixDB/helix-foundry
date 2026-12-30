import type { QueryClient } from "@tanstack/react-query";
import { matchPath } from "react-router-dom";
import { dashboardQueries } from "./areas/dashboards/queries";
import { lastOntology } from "./areas/ontology/last-ontology";
import { ontologyQueries } from "./areas/ontology/queries";

/**
 * Reads what the page a visit opens on reads first, beside what the shell
 * waits for rather than after it: the dashboard, or the list of them;
 * Founder's thread; the loads of the ontology open (else the one last
 * opened, which /ask, /explore and /ontology open). The page takes each from
 * the cache. All of them are the WFE's to refuse, and a grantee may ask for
 * each (it answers with what their grants hold); a refusal here is dropped,
 * and the page asks again and says why.
 */
export function prefetchPage(
  qc: QueryClient,
  ws: string,
  { pathname, search }: { pathname: string; search: string },
) {
  if (matchPath("/dashboards", pathname))
    return void qc.prefetchQuery(dashboardQueries.list(ws));
  const dashboard = matchPath("/dashboards/:id", pathname)?.params.id;
  if (dashboard)
    return void qc.prefetchQuery(dashboardQueries.dashboard(ws, dashboard));
  const chat =
    (pathname === "/" || matchPath("/ask/*", pathname)) &&
    new URLSearchParams(search).get("chat");
  if (chat)
    void import("./areas/agent/queries")
      .then(({ agentQueries }) =>
        qc.prefetchQuery(agentQueries.thread(ws, chat)),
      )
      .catch(() => {});
  const at =
    pathname === "/"
      ? { params: { ontologyId: undefined } }
      : ["/ask", "/explore", "/ontology"]
          .map((p) => matchPath(`${p}/:ontologyId?/*`, pathname))
          .find(Boolean);
  // The wizard and the sample's tour are no ontology's.
  if (!at || ["/ontology/new", "/ontology/sample"].includes(pathname)) return;
  const ontology = at.params.ontologyId ?? lastOntology(ws);
  if (ontology) void qc.prefetchQuery(ontologyQueries.loads(ws, ontology));
}
