import {
  createContext,
  useContext,
  useEffect,
  useRef,
  type ReactNode,
} from "react";
import { Outlet, useLocation, useNavigate, useParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Shapes } from "lucide-react";
import type {
  FoundryOntology,
  ListLoadsResponse,
  ListOntologiesResponse,
} from "../../../shared/wfe";
import { ApiError, errorText } from "../../api";
import {
  Button,
  ButtonLink,
  EmptyState,
  FilterSelect,
  Page,
  PageHeader,
  Skeleton,
  SkeletonText,
  cx,
  usePreview,
} from "../../kit";
import { readStorage, writeStorage } from "../../kit/util";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { ontologyDatabase } from "../explore/reads";
import { myAccessQuery } from "../workspace/access-api";
import { readAccess } from "../workspace/access-model";
import { TenantReadsProvider } from "../explore/tenant-reads";
import { ontologySetup, type OntologySetup } from "./model";
import {
  POLL_MS,
  isBusyLoad,
  jobEnded,
  jobsSeen,
  ontologyQueries,
  questionQueries,
  type JobsSeen,
} from "./queries";
import { refreshSummary } from "../reviews/cards-api";

// /ontology/:ontologyId/*, /explore/:ontologyId/* and /ask/:ontologyId:
// every page of one ontology runs inside its scope, which loads the
// ontology once (its database, current version, current load and live job)
// and hands it down. Pages read it with useOntology(), and its database
// through one shared limiter (useTenantReads()). When a job ends,
// everything read under the ontology is read again: an extract may have
// written into a load that is no longer current. The scope also remembers
// the ontology last opened in this browser, which /explore and /ask open.

export type OntologyScopeValue = {
  // The ontology's id, as in the URL.
  id: string;
  ontology: FoundryOntology;
};
const OntologyContext = createContext<OntologyScopeValue | null>(null);

/**
 * What useOntology() and the reads of `ontology`'s database need, for
 * `children`: OntologyScope's, and a page outside the ontology's routes
 * that shows one of its parts (the sample's tour, its first answer).
 */
export function InOntology({
  ontology,
  children,
}: {
  ontology: FoundryOntology;
  children: ReactNode;
}) {
  return (
    <OntologyContext.Provider value={{ id: ontology.id, ontology }}>
      {/* Keyed: a page switched to another ontology starts afresh. */}
      <TenantReadsProvider
        key={ontology.id}
        database={ontologyDatabase(ontology)}
        queryLimit={ontology.queryLimit}
      >
        {children}
      </TenantReadsProvider>
    </OntologyContext.Provider>
  );
}

/** The ontology the page is under. Only valid inside its context. */
export function useOntology(): OntologyScopeValue {
  const scope = useContext(OntologyContext);
  if (!scope) throw new Error("useOntology outside an ontology's pages");
  return scope;
}

/** The ontology's display name, or its id while it has none. */
export const ontologyName = (o: FoundryOntology) => o.name || o.id;

// Per workspace: ontology ids are the workspace's own.
const lastKey = (ws: string) => "foundry.ontology.last.v1:" + ws;
/** The id of the ontology last opened in this browser, or "". */
export const lastOntology = (ws: string) => readStorage(lastKey(ws));
/**
 * Where `o`'s setup is (ontologySetup), for its overview: its versions and
 * generations only while no version is current, and its questions once it
 * has a load: Explore or ask is done only once it has a question, so its
 * one-click questions stay until someone asks. Undefined while the lists it
 * reads are first read. A list that failed reads as empty, and setup holds
 * still while it is read again: what setup shows reads the same lists, so a
 * setup that went back to loading would unmount them, and mounting them
 * again would read a failed list again, without end.
 */
export function useOntologySetup(
  ws: string,
  o: FoundryOntology,
): OntologySetup | undefined {
  const oid = o.id,
    drafting = !o.currentVersionId;
  const versions = useQuery({
      ...ontologyQueries.versions(ws, oid),
      enabled: drafting,
    }),
    generations = useQuery({
      ...ontologyQueries.generations(ws, oid),
      enabled: drafting,
    });
  const asking = !!o.currentLoad;
  const questions = useQuery({
    ...questionQueries.list(ws, oid),
    enabled: asking,
  });
  // Only the lists this reads: a disabled query still shows its key's state,
  // which other pages fetch.
  if (
    [drafting && versions, drafting && generations, asking && questions].some(
      (q) => q && q.isLoading && !q.errorUpdateCount,
    )
  )
    return undefined;
  return ontologySetup({
    ontology: o,
    versions: versions.data?.versions || [],
    generations: generations.data?.generations || [],
    asked: !!questions.data?.questions?.length,
  });
}

export function OntologyScope() {
  const { id: ws } = useWorkspace();
  const { ontologyId = "" } = useParams(),
    { pathname } = useLocation();
  const qc = useQueryClient();
  // The Ontologies panel's list holds this ontology already (the workspace
  // waits for it), so its pages render from that row at once while the GET
  // reads it fresh behind them. One just created and not yet listed waits.
  const listed = qc
    .getQueryData<ListOntologiesResponse>(ontologyQueries.list(ws).queryKey)
    ?.ontologies?.find((x) => x.id === ontologyId);
  const query = useQuery({
    ...ontologyQueries.ontology(ws, ontologyId),
    placeholderData: listed && { ontology: listed },
  });
  // The loads list, with every load's jobs, is polled while the ontology has
  // a live job or a load is being written or deleted. The end of each job,
  // even one the next job of a chain follows at once, refreshes every read.
  // It is read beside the ontology, not after it.
  const activeJob = !!query.data?.ontology.activeJob;
  const loads = useQuery({
    ...ontologyQueries.loads(ws, ontologyId),
    enabled: !!ontologyId,
    refetchInterval: (q: { state: { data?: ListLoadsResponse } }) =>
      activeJob || q.state.data?.loads?.some(isBusyLoad) ? POLL_MS : false,
  });
  const seen = useRef<{ ontologyId: string; jobs: JobsSeen } | null>(null);
  useEffect(() => {
    if (!loads.data) return;
    const jobs = jobsSeen(loads.data.loads),
      before = seen.current;
    seen.current = { ontologyId, jobs };
    if (before?.ontologyId === ontologyId && jobEnded(before.jobs, jobs)) {
      void qc.invalidateQueries({ queryKey: [ws, "ontology", ontologyId] });
      // What a load holds decides who reads it through grants.
      void qc.invalidateQueries({ queryKey: myAccessQuery(ws).queryKey });
      // And what it asks a person to decide.
      void refreshSummary(qc, ws);
    }
  }, [loads.data, ontologyId]);
  // The Ontologies panel's list isn't polled: each fresh read of this
  // ontology (its last load, name and database) replaces its row there, so
  // the row's status dot follows a load as it ends.
  const fresh = query.isPlaceholderData ? undefined : query.data?.ontology;
  useEffect(() => {
    if (!fresh) return;
    qc.setQueryData<ListOntologiesResponse>(
      ontologyQueries.list(ws).queryKey,
      (old) =>
        old && {
          ...old,
          ontologies: old.ontologies?.map((o) =>
            o.id === fresh.id ? fresh : o,
          ),
        },
    );
  }, [fresh, ws]);
  // A page preview opens nothing: the ontology last opened stays.
  const found = !!query.data,
    preview = usePreview();
  useEffect(() => {
    if (found && !preview) writeStorage(lastKey(ws), ontologyId);
  }, [found, ws, ontologyId, preview]);
  if (query.isPending) {
    // Only an ontology the list doesn't hold yet (one just created) waits
    // here, on its page's header: a listed one renders from its row. The
    // overview is then most likely wide, its subtitle on two lines; the
    // Explorer's and Ask's pages have no header.
    const base = paths.ontology(ontologyId),
      at = pathname.replace(/\/$/, ""),
      overview = at === base;
    return (
      <Page width={overview ? "wide" : "default"}>
        {overview ? (
          <PageHeader
            breadcrumbs={[{ label: "Ontologies", to: paths.ontologies() }]}
            loading={{ subtitle: 2, meta: true, actions: true }}
          />
        ) : (
          at.startsWith(base + "/") && (
            <PageHeader
              breadcrumbs={[
                { label: "Ontologies", to: paths.ontologies() },
                { label: <Skeleton width={96} />, to: base },
              ]}
              loading
            />
          )
        )}
        <SkeletonText lines={6} />
      </Page>
    );
  }
  if (!query.data)
    return (
      <Page width="narrow">
        <EmptyState
          icon={Shapes}
          title={
            query.error instanceof ApiError && query.error.status === 404
              ? "This ontology doesn’t exist"
              : "Couldn’t load the ontology"
          }
          text={
            query.error instanceof ApiError && query.error.status === 404
              ? "It may have been deleted, or it belongs to another workspace."
              : errorText(query.error)
          }
          action={
            <span className="on-card-actions">
              <ButtonLink to={paths.ontologies()}>Go to Ontologies</ButtonLink>
              {!(
                query.error instanceof ApiError && query.error.status === 404
              ) && <Button onClick={() => void query.refetch()}>Retry</Button>}
            </span>
          }
        />
      </Page>
    );
  return (
    <InOntology ontology={query.data.ontology}>
      <Outlet />
    </InOntology>
  );
}

/**
 * The ontology picker of Ask's header (the Explorer has none: an
 * ontology's Explorer link opens its own): the workspace's ontologies the
 * user reads (readAccess) by name, `ontologyId` chosen. Choosing one opens `to` of it, which leaves this one's `?load=`
 * and the rest of the page's view behind.
 */
export function OntologyPicker({
  ontologyId: o,
  to,
  className,
}: {
  ontologyId: string;
  to: (ontologyId: string) => string;
  className?: string;
}) {
  const me = useWorkspace(),
    { id: ws } = me,
    navigate = useNavigate();
  const list = (
    useQuery(ontologyQueries.list(ws)).data?.ontologies || []
  ).filter((x) => x.id === o || readAccess(me, x) !== "none");
  const own = useQuery(ontologyQueries.ontology(ws, o)).data?.ontology;
  // The page's own until the list is read (or if it doesn't name it yet).
  const ontologies = list.some((x) => x.id === o)
    ? list
    : [{ ...own, id: o }, ...list];
  return (
    <FilterSelect
      label="Ontology"
      compactLabel
      className={cx("ex-load-picker", className)}
      value={o}
      onChange={(id) => navigate(to(id))}
      options={ontologies.map((x) => ({ value: x.id, label: ontologyName(x) }))}
    />
  );
}
