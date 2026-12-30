import {
  createContext,
  useContext,
  useEffect,
  useMemo,
  type ReactNode,
} from "react";
import type { FoundryOntology } from "@/shared/wfe";
import {
  createQueryExecutor,
  type DatabaseQueryResult,
  type DatabaseQueryTarget,
  type QueryExecutor,
} from "./database-query";
import {
  createRequestLimiter,
  delay,
  pacingFor,
  RATE_LIMIT_RETRY_DELAYS_MS,
  type RequestLimiter,
} from "./explorer/lib/request-limiter";
import { KeptGraphs } from "./explorer/lib/kept-graphs";
import { useWorkspace } from "../../ui";

// The gateway limits how often a database is read, by the workspace's plan
// (the ontology's queryLimit), whoever reads it. So every page of an
// ontology reads its database through one limiter: both Explorer canvases
// (compare draws two), Records, an entity's and a document's view, the
// compare diff and the Loads page's counts. The
// ontology's scope (../ontology/scope.tsx) provides it per database, built
// on the database's target with its creation time, so a read of a database
// still starting fails as "starting" (./database-query.ts).

export type TenantReads = {
  /** The database's limiter; the Explorer paces its own requests through it. */
  limiter: RequestLimiter;
  /**
   * A read for a page (Records, an entity, a document, counts): it goes at
   * once and takes a token, so the Explorer's own requests that follow wait
   * their turn; a read the database rate-limits is tried again after 1, 2
   * and 4 s.
   */
  read: QueryExecutor;
  /** The same read waiting its turn, for background work (counts, diffs). */
  readLater: QueryExecutor;
};

const rateLimited = (r: DatabaseQueryResult) =>
  !r.ok &&
  r.kind === "database" &&
  (r.code === "rate_limited" || (r.status === 429 && r.code === null));

const cancelled = (): DatabaseQueryResult => ({
  ok: false,
  kind: "aborted",
  status: 0,
  code: null,
  message: "The query was cancelled.",
  elapsedMs: 0,
});

/**
 * Reads through `limiter` with `execute`, retrying a rate-limited read.
 * `automatic` reads wait for a slot and a token; others go at once.
 */
export function pacedReads(
  limiter: RequestLimiter,
  execute: QueryExecutor,
  automatic: boolean,
  retryDelaysMs: readonly number[] = RATE_LIMIT_RETRY_DELAYS_MS,
): QueryExecutor {
  return async (request, options = {}) => {
    const { signal } = options;
    for (let retry = 0; ; retry += 1) {
      const release = await limiter.acquire({ automatic, signal });
      if (!release) return cancelled();
      let result: DatabaseQueryResult;
      try {
        result = await execute(request, options);
      } finally {
        release();
      }
      if (rateLimited(result)) limiter.refused();
      if (
        !rateLimited(result) ||
        retry >= retryDelaysMs.length ||
        signal?.aborted
      )
        return result;
      if (!(await delay(retryDelaysMs[retry]!, signal))) return cancelled();
    }
  };
}

/** One database's reads, built once per database and paced by its limit. */
export function tenantReads(
  database: DatabaseQueryTarget,
  execute: QueryExecutor = createQueryExecutor(database),
  queryLimit?: FoundryOntology["queryLimit"],
): TenantReads {
  const limiter = createRequestLimiter(pacingFor(queryLimit));
  return {
    limiter,
    read: pacedReads(limiter, execute, false),
    readLater: pacedReads(limiter, execute, true),
  };
}

const TenantReadsContext = createContext<
  (TenantReads & { graphs: KeptGraphs }) | null
>(null);

/**
 * Gives the pages under it one limiter for `database`, paced by its plan's
 * `queryLimit`; a limit that changes (a plan bought, or one read later)
 * repaces the limiter they already hold. It also holds the graphs the
 * Explorer left (./explorer/lib/kept-graphs.ts), and starts with none
 * whenever the database, the workspace, the user or what they may read
 * changes, so none outlives the access it was read with.
 */
export function TenantReadsProvider({
  database: { tenantId, createdAt },
  queryLimit,
  children,
}: {
  database: DatabaseQueryTarget;
  queryLimit?: FoundryOntology["queryLimit"];
  children: ReactNode;
}) {
  const reads = useMemo(
    () =>
      tenantReads(
        { kind: "tenant", tenantId, createdAt },
        undefined,
        queryLimit,
      ),
    [tenantId, createdAt],
  );
  useEffect(
    () => reads.limiter.pace(pacingFor(queryLimit)),
    [reads, queryLimit?.requestsPerSecond, queryLimit?.burst],
  );
  const { id: ws, user, role, queryRead, grantee, granted } = useWorkspace(),
    access = JSON.stringify([ws, user.id, role, queryRead, grantee, granted]);
  const value = useMemo(
    () => ({ ...reads, graphs: new KeptGraphs() }),
    [reads, access],
  );
  return (
    <TenantReadsContext.Provider value={value}>
      {children}
    </TenantReadsContext.Provider>
  );
}

/** The ontology's database's reads. Only valid inside <TenantReadsProvider>. */
export function useTenantReads(): TenantReads & { graphs: KeptGraphs } {
  const reads = useContext(TenantReadsContext);
  if (!reads) throw new Error("useTenantReads outside an ontology's pages");
  return reads;
}
