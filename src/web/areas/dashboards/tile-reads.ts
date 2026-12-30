import type { OntologyQuery } from "../../../shared/wfe";
import { ApiError, errorText } from "../../api";
import { ReadFailed } from "../explore/database-query";
import {
  createRequestLimiter,
  type RequestLimiter,
} from "../explore/explorer/lib/request-limiter";
import { readGraph } from "../explore/graph-read";
import {
  tileBatches,
  tileDraw,
  type TileDrawing,
  type TileFailure,
} from "./model";

// A dashboard's tile reads. Each tile's answer is a query of its own
// (queries.ts dashboardQueries.tile), so an edit, a retry or a new tile reads
// that tile alone; the tiles asked for together go to the WFE a few at a time
// (model.ts tileBatches), and each draws as its batch lands. A tile its
// request ran out of time for is asked for once more, alone, with the whole
// of a request's time to itself.

/** What a tile's read asks: its query, of one load. */
export type TileAsk = {
  ws: string;
  ontologyId: string;
  loadId: string;
  query: OntologyQuery;
  signal: AbortSignal;
};
type Waiting = TileAsk & {
  resolve: (drawing: TileDrawing) => void;
  reject: (error: unknown) => void;
};

/** A tile whose read answered that it can't be drawn, and why. */
export class TileFailed extends Error {
  constructor(readonly failure: TileFailure) {
    super(failure.message);
  }
}

// A workspace runs four reads at once, whoever asks, and refuses a fifth
// (graph-read.ts waits and asks again). A dashboard of several ontologies
// takes three of them at most, so it neither refuses itself nor fills the
// workspace's; graph-read.ts holds each ontology to two.
const AT_ONCE = { maxInFlight: 3, perSecond: 1000, burst: 1000 };
const slots = new Map<string, RequestLimiter>();

async function send(batch: Waiting[], again = false): Promise<void> {
  // The request is dropped once no tile of it is wanted any more.
  const stop = new AbortController();
  const dropped = () => {
    if (batch.every((t) => t.signal.aborted)) stop.abort();
  };
  for (const t of batch) t.signal.addEventListener("abort", dropped);
  dropped();
  const { ws, ontologyId, loadId } = batch[0]!;
  const limiter =
    slots.get(ws) || slots.set(ws, createRequestLimiter(AT_ONCE)).get(ws)!;
  const release = await limiter.acquire({
    automatic: true,
    signal: stop.signal,
  });
  try {
    if (!release)
      throw new DOMException("The read was cancelled.", "AbortError");
    const outcomes = await readGraph(
      ws,
      ontologyId,
      loadId,
      batch.map((t) => ({ query: t.query })),
      { signal: stop.signal },
    );
    batch.forEach((t, i) => {
      const draw = tileDraw(outcomes[i], t.query);
      if (draw.kind === "drawn") t.resolve(draw);
      // Once only: a read too slow even alone fails.
      else if (draw.code === "time" && !again) void send([t], true);
      else t.reject(new TileFailed(draw));
    });
  } catch (e) {
    for (const t of batch) t.reject(e);
  } finally {
    release?.();
  }
}

let waiting: Waiting[] = [];

/**
 * Reads a tile's query over its load as the caller: resolves to its drawing,
 * and rejects with TileFailed when the read can't be answered, else with the
 * request's own failure (tileFailure words either). Tiles asked for in one
 * turn of the event loop share requests, in the order asked.
 */
export function readTile(ask: TileAsk): Promise<TileDrawing> {
  return new Promise((resolve, reject) => {
    if (!waiting.length)
      setTimeout(() => {
        const asked = waiting.filter((t) => !t.signal.aborted);
        waiting = [];
        for (const batch of tileBatches(asked)) void send(batch);
      });
    waiting.push({ ...ask, resolve, reject });
  });
}

/**
 * Why a tile couldn't be read, for a person, and whether reading it again may
 * work: a read out of time, a busy reader, a database still starting, a 5xx
 * or a dropped connection may; what the engine or the WFE refuses (a query it
 * can't answer, a load the viewer may not read, queries paused) won't, and
 * leaves nothing the tile drew before to show.
 *
 * @example
 * tileFailure(new ApiError("the graph reader failed; try again", 503)); // { message: "The graph reader failed; try again.", transient: true }
 * tileFailure(new ApiError("permission denied", 403)); // { message: "Permission denied.", transient: false }
 */
export function tileFailure(e: unknown): {
  message: string;
  transient: boolean;
} {
  if (e instanceof TileFailed)
    return { message: e.message, transient: e.failure.code === "time" };
  const refused =
    e instanceof ApiError
      ? e.status < 500 && e.status !== 408 && e.status !== 429
      : e instanceof ReadFailed && e.failure.kind === "disabled";
  return { message: errorText(e), transient: !refused };
}
