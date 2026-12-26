import { useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { usePreview } from "../../kit";
import { reloadParam, type ReloadParamContext } from "./reload-model";

/** One opening of the Load dialog on Reload subgraphs, with `subgraph` ticked. */
export type ReloadRequest = { subgraph: string };

/**
 * `?reload=<name>` (a subgraph row's Reload, the version page's link): once
 * the page has read what `reloadParam` needs (`ctx`, null until then), the
 * subgraph to open the Load dialog's Reload subgraphs with, ticked, or null.
 * Each opening is a new object, so the same row's Reload clicked again
 * opens the dialog again. Decided once per parameter: it is dropped with
 * `replace` either way, so Back and a refresh don't open the dialog again.
 * A page preview reads it and changes nothing.
 */
export function useReloadParam(
  ctx: ReloadParamContext | null,
): ReloadRequest | null {
  const [params, setParams] = useSearchParams(),
    preview = usePreview();
  const name = params.get("reload");
  const [opened, setOpened] = useState<ReloadRequest | null>(null);
  useEffect(() => {
    if (preview || name === null || !ctx) return;
    const decided = reloadParam(name, ctx);
    if (decided.kind === "open") setOpened({ subgraph: decided.subgraph });
    setParams(
      (p) => {
        const next = new URLSearchParams(p);
        next.delete("reload");
        return next;
      },
      { replace: true },
    );
  }, [preview, name, ctx, setParams]);
  return opened;
}
