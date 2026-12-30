import { useMemo, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { CircleAlert } from "lucide-react";
import type { EntityRef, Unfilled } from "../../../shared/foundry-read";
import type {
  DashboardTile,
  OntologyQuery,
  QueryOutput,
} from "../../../shared/wfe";
import { Button } from "../../kit";
import { useWorkspace } from "../../ui";
import { UnfilledNote } from "../explore/derived";
import { entityId } from "../explore/model";
import { namingOf } from "../explore/naming";
import { AskVisual, AskVisualWait } from "../ontology/ask-visual";
import { withLoad } from "../ontology/model";
import { ontologyPaths } from "../ontology/paths";
import { ontologyQueries } from "../ontology/queries";
import { returnsColumns, tileGlyph, tileLimit } from "./model";

// One tile of a dashboard: its query's output drawn as the Analyst draws an
// answer's visual (ask-visual.tsx: a figure, a chart with its table a
// toggle away, or the table), titled by the tile and shown as it asks, an
// entity it names a link to its page in the load the tile read. Until it is
// read, its frame and title stand over a placeholder as tall as what it will
// draw. A tile that has nothing to draw says why in its place.

/** The load a tile reads, with the version it is read at when it is its ontology's current one. */
export type TileLoad = {
  ontologyId: string;
  loadId: string;
  versionId?: string;
};

/** What a tile has to show, as the page read it. */
export type TileState =
  // Its load isn't known until the ontologies are read.
  | { kind: "waiting"; from?: TileLoad }
  // Its ontology has no current load.
  | { kind: "unloaded" }
  // Its ontology is deleted, or the viewer can't open it.
  | { kind: "gone" }
  // `retry` when reading it again may work.
  | { kind: "failed"; message: string; retry?: () => void }
  | {
      kind: "drawn";
      output: QueryOutput;
      query: OntologyQuery;
      // Rules the answer rests on that checked an empty field.
      unfilled: Unfilled[];
      from: TileLoad;
      // An earlier drawing (of the load before, or one whose refresh failed),
      // shown while its read is made again.
      reading: boolean;
    };

/**
 * How a tile names what its load holds: where an entity opens (its page,
 * reading that load; its id says whether the type is keyed) and the load's
 * version's naming, which heads its columns. The version is read only for a
 * tile whose query returns columns, beside the tile's own read; the loads
 * are listed only for a load that isn't its ontology's current one.
 */
function useLoadNaming(from: TileLoad | undefined, columns: boolean) {
  const { id: ws } = useWorkspace();
  const { ontologyId = "", loadId = "", versionId: current } = from ?? {};
  const loads = useQuery({
    ...ontologyQueries.loads(ws, ontologyId),
    enabled: columns && !!from && !current,
  });
  const versionId =
    current || loads.data?.loads?.find((l) => l.id === loadId)?.versionId || "";
  const version = useQuery({
    ...ontologyQueries.version(ws, ontologyId, versionId),
    enabled: columns && !!versionId,
  });
  return useMemo(() => {
    const naming = namingOf(version.data?.version);
    return {
      naming,
      href: (r: EntityRef) => {
        const t = naming.types.get(r.type);
        if (!t) return undefined;
        const id = entityId(
          t.key.length
            ? { type: r.type, key: r.id }
            : { type: r.type, name: r.id },
        );
        return withLoad(ontologyPaths.entity(ontologyId, id), loadId);
      },
    };
  }, [version.data, ontologyId, loadId]);
}

/** Why a tile has nothing to draw, in words. */
const NOTES: Record<
  Exclude<TileState["kind"], "drawn" | "waiting" | "failed">,
  string
> = {
  unloaded:
    "Its ontology has nothing loaded yet. It shows here once a load of it is current.",
  gone: "It reads an ontology that was deleted or isn’t shared with you.",
};

/** A tile as its state has it, with `actions` in its head. */
export function Tile({
  tile,
  state,
  actions,
}: {
  tile: DashboardTile;
  state: TileState;
  actions?: ReactNode;
}) {
  const { href, naming } = useLoadNaming(
    state.kind === "drawn" || state.kind === "waiting" ? state.from : undefined,
    returnsColumns(tile.query),
  );
  switch (state.kind) {
    case "drawn":
      return (
        <>
          <AskVisual
            busy={state.reading}
            output={state.output}
            query={state.query}
            hint={{ kind: tile.visual.kind, title: tile.title }}
            href={href}
            naming={naming}
            actions={actions}
          />
          <UnfilledNote unfilled={state.unfilled} />
        </>
      );
    case "waiting": {
      const glyph = tileGlyph(tile);
      return (
        <AskVisualWait
          title={tile.title}
          as={glyph === "bar" || glyph === "line" ? "chart" : glyph}
          limit={tileLimit(tile.query)}
          actions={actions}
        />
      );
    }
    default:
      return (
        <figure className="ak-visual db-tile-note" aria-label={tile.title}>
          <div className="ak-visual-head">
            <div className="ak-visual-title">{tile.title}</div>
            {actions && <div className="ak-visual-actions">{actions}</div>}
          </div>
          <p
            className="db-tile-why"
            role={state.kind === "failed" ? "alert" : undefined}
          >
            <CircleAlert size={14} aria-hidden />
            <span>
              {state.kind === "failed"
                ? `Couldn’t read it: ${state.message}`
                : NOTES[state.kind]}
            </span>
          </p>
          {state.kind === "failed" && state.retry && (
            <div>
              <Button size="sm" onClick={state.retry}>
                Retry
              </Button>
            </div>
          )}
        </figure>
      );
  }
}
