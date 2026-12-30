import type { XY } from "../canvas/placement";
import type { ExplorerState } from "./graph-store";
import type { SeedingState } from "./seeding";
import type { Selection } from "./types";

// The graphs an explorer left on its canvas, for the reader who comes back:
// an entity's page and Back, Records and back. In memory only, and held by
// the ontology's reads (../../tenant-reads.tsx), so they go with whatever
// says who reads what: leaving the ontology's pages, another workspace or
// user, another database, or a change of the reader's access.

/** How many graphs are kept: the last load read, and the one before it. */
export const KEPT_GRAPHS = 2;
/** A graph left longer ago than this is read again. */
export const KEPT_FOR_MS = 15 * 60_000;

/** What the canvas showed: each node's place, the layout's warmth and the camera. */
export interface CanvasSnapshot {
  positions: ReadonlyMap<string, XY>;
  alpha: number;
  /** The world point in the middle of the canvas, whose size may differ next time. */
  center: XY;
  scale: number;
}

/** The explorer's data as it was left (useExplorerGraph's `snapshot`). */
export interface GraphSnapshot {
  state: ExplorerState;
  /** The load's ended jobs when the graph was read (see `find`). */
  revision: string;
  seeding: SeedingState;
  canShowMore: boolean;
  /** Labels counted, those left to count, and the large sides the reader chose to expand. */
  counted: ReadonlySet<string>;
  backlog: ReadonlySet<string>;
  confirmedSides: ReadonlySet<string>;
}

export interface KeptGraph {
  graph: GraphSnapshot;
  canvas: CanvasSnapshot;
  selected: Selection | null;
  history: Selection[];
  sampleNoticeDismissed: boolean;
}

/**
 * The last graphs left, by what they show (the load, its version, and
 * whether Foundry's internals show).
 *
 * @example
 * const graphs = new KeptGraphs();
 * graphs.keep("load_1", left); // left.graph.revision is "job_1"
 * graphs.find("load_1", "job_1") === left; // true
 * graphs.find("load_1", "job_1,job_2"); // null: a job on the load ended since
 */
export class KeptGraphs {
  private readonly graphs = new Map<string, { left: KeptGraph; at: number }>();

  /**
   * The graph left under `key`, unless a job on its load ended since it was
   * read (`revision` differs, or isn't known) or it is old. It stays until
   * dropped: React may ask twice.
   */
  find(
    key: string,
    revision: string | null,
    now = Date.now(),
  ): KeptGraph | null {
    const kept = this.graphs.get(key);
    return kept &&
      kept.left.graph.revision === revision &&
      now - kept.at < KEPT_FOR_MS
      ? kept.left
      : null;
  }

  keep(key: string, left: KeptGraph, now = Date.now()): void {
    this.graphs.delete(key);
    this.graphs.set(key, { left, at: now });
    for (const oldest of this.graphs.keys()) {
      if (this.graphs.size <= KEPT_GRAPHS) break;
      this.graphs.delete(oldest);
    }
  }

  drop(key: string): void {
    this.graphs.delete(key);
  }
}
