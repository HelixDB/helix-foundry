import type { OntologyQuery } from "../../../shared/wfe";
import { ApiError, errorText } from "../../api";
import { ReadFailed } from "../explore/database-query";
import {
  createRequestLimiter,
  type RequestLimiter,
} from "../explore/explorer/lib/request-limiter";
import { readGraph } from "../explore/graph-read";
import {
  OUT_OF_TIME,
  tileBatches,
  tileDraw,
  type TileDrawing,
  type TileFailure,
} from "./model";

// A dashboard's tile reads. Each tile's answer is a query of its own
// (queries.ts dashboardQueries.tile), so an edit, a retry or a new tile reads
// that tile alone; the tiles asked for together go to the WFE a few at a time
// (model.ts tileBatches), and each draws as its batch lands. A tile its
// request ran out of time for, or whose request's rules had spent their work
// on the tiles before it, is asked for once more, alone, with the whole of a
// request's allowance to itself: one such read at a time, and none once a
// load's have shown that it is the database that is slow (RAN_OUT_MOST).

/** What a tile's read asks: its query, of one load. */
export type TileAsk = {
  ws: string;
  ontologyId: string;
  loadId: string;
  query: OntologyQuery;
  signal: AbortSignal;
};
/**
 * What a tile's read answered: its drawing, or that the viewer can't have
 * one. A refusal is an answer, not a failure of the read: it takes the place
 * of what the tile drew before, and stands until another answer lands.
 */
export type TileAnswer = TileDrawing | { kind: "refused"; message: string };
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
// A tile read alone may take a whole request's time, so a workspace's go one
// after another: the rest of its slots are other readers'.
const ALONE_AT_ONCE = { ...AT_ONCE, maxInFlight: 1 };
const alone = new Map<string, RequestLimiter>();

/**
 * How many of a load's tiles in a row may run out of time alone before its
 * others aren't asked again: one is a slow query, two a slow database, which
 * a read for every tile would only keep busy.
 */
const RAN_OUT_MOST = 2;
/** By load, how many tiles in a row ran out of time alone, of those asked for together. */
type RanOut = Map<string, number>;

const limiterOf = (
  limiters: Map<string, RequestLimiter>,
  ws: string,
  pacing: typeof AT_ONCE,
) =>
  limiters.get(ws) || limiters.set(ws, createRequestLimiter(pacing)).get(ws)!;

/** Asks for one tile alone, in its turn, unless its load is given up on by then. */
async function sendAlone(tile: Waiting, ranOut: RanOut): Promise<void> {
  const release = await limiterOf(alone, tile.ws, ALONE_AT_ONCE).acquire({
    automatic: true,
    signal: tile.signal,
  });
  try {
    if ((ranOut.get(tile.loadId) ?? 0) >= RAN_OUT_MOST)
      tile.reject(new TileFailed(OUT_OF_TIME));
    else await send([tile], ranOut, true);
  } finally {
    release?.();
  }
}

async function send(
  batch: Waiting[],
  ranOut: RanOut,
  again = false,
): Promise<void> {
  // The request is dropped once no tile of it is wanted any more.
  const stop = new AbortController();
  const dropped = () => {
    if (batch.every((t) => t.signal.aborted)) stop.abort();
  };
  for (const t of batch) t.signal.addEventListener("abort", dropped);
  dropped();
  const { ws, ontologyId, loadId } = batch[0]!;
  // Once only: a read too slow even alone fails. A request's reads run in
  // turn, so the first to run out had the most of its time: it goes last,
  // after those that had none.
  const late = ([first, ...rest]: Waiting[]) => {
    if (!first) return;
    if (!again) for (const t of [...rest, first]) void sendAlone(t, ranOut);
    else {
      ranOut.set(loadId, (ranOut.get(loadId) ?? 0) + 1);
      first.reject(new TileFailed(OUT_OF_TIME));
    }
  };
  const release = await limiterOf(slots, ws, AT_ONCE).acquire({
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
    const slow = batch.filter((t, i) => {
      const draw = tileDraw(outcomes[i], t.query);
      if (draw.kind === "failed" && draw.code === "time") return true;
      if (again) ranOut.delete(loadId);
      if (draw.kind === "drawn") t.resolve(draw);
      else if (draw.code === "work" && batch.length > 1)
        void sendAlone(t, ranOut);
      else t.reject(new TileFailed(draw));
      return false;
    });
    late(slow);
  } catch (e) {
    // The whole request ran out of time (504), with none of its answers.
    if (e instanceof ApiError && e.status === 504) late(batch);
    else for (const t of batch) t.reject(e);
  } finally {
    release?.();
  }
}

let waiting: Waiting[] = [];

/**
 * Reads a tile's query over its load as the caller: resolves to its drawing
 * or to why it is refused one, and rejects with a failure that may pass
 * (tileFailure words it). Tiles asked for in one turn of the event loop share
 * requests, in the order asked.
 */
export function readTile(ask: TileAsk): Promise<TileAnswer> {
  return new Promise<TileAnswer>((resolve, reject) => {
    if (!waiting.length)
      setTimeout(() => {
        const asked = waiting.filter((t) => !t.signal.aborted);
        waiting = [];
        const ranOut: RanOut = new Map();
        for (const batch of tileBatches(asked)) void send(batch, ranOut);
      });
    waiting.push({ ...ask, resolve, reject });
  }).catch((e: unknown) => {
    const { message, transient } = tileFailure(e);
    if (transient) throw e;
    return { kind: "refused", message };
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
