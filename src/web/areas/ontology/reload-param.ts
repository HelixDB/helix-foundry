import { useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { usePreview } from "../../kit";
import { reloadParam, type ReloadParamContext } from "./reload-model";

/**
 * `?reload=<name>` (a subgraph row's Reload, the version page's link): once
 * the page has read what `reloadParam` needs (`ctx`, null until then), the
 * subgraph to open the Load dialog's Reload subgraphs with, ticked, or null.
 * Decided once: the parameter is dropped with `replace` either way, so Back
 * and a refresh don't open the dialog again. A page preview reads it and
 * changes nothing.
 */
export function useReloadParam(ctx: ReloadParamContext | null): string | null {
  const [params, setParams] = useSearchParams(),
    preview = usePreview();
  const name = params.get("reload");
  const [opened, setOpened] = useState<string | null>(null);
  useEffect(() => {
    if (preview || name === null || !ctx) return;
    const decided = reloadParam(name, ctx);
    if (decided.kind === "open") setOpened(decided.subgraph);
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
