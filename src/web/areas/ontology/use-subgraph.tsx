import { useEffect } from "react";
import { useSearchParams } from "react-router-dom";
import { FilterSelect, Segmented } from "../../kit";
import * as subgraphs from "./subgraphs";

// One subgraph of a split version, chosen with `?subgraph=<name>`: the
// version's page and the overview read through it. A whole version has no
// filter, and a name it can't have is taken out of the URL.

/** Past this many subgraphs the filter is a select, not a row of buttons. */
const SEGMENTED_MAX = 6;

/**
 * The subgraph `?subgraph=` names, or null for all of the version, and how
 * to choose another. A name the layout doesn't declare (any name, on a whole
 * version) is removed from the URL with a `replace`; while the layout isn't
 * known yet (undefined) the parameter is left alone.
 */
export function useSubgraphParam(
  layout: subgraphs.Layout | undefined,
): [
  subgraphs.SubgraphName | null,
  (name: subgraphs.SubgraphName | null) => void,
] {
  const [params, setParams] = useSearchParams();
  const raw = params.get("subgraph");
  const name = layout ? subgraphs.subgraphParam(layout, raw) : null;
  const stray = !!layout && raw !== null && name === null;
  useEffect(() => {
    if (stray)
      setParams(
        (p) => {
          const next = new URLSearchParams(p);
          next.delete("subgraph");
          return next;
        },
        { replace: true },
      );
  }, [stray]);
  return [
    name,
    (chosen) =>
      setParams(
        (p) => {
          const next = new URLSearchParams(p);
          if (chosen === null) next.delete("subgraph");
          else next.set("subgraph", chosen);
          return next;
        },
        { replace: true },
      ),
  ];
}

/** All of a split version, or one of its subgraphs. Nothing for a whole version. */
export function SubgraphFilter({
  layout,
  value,
  onChange,
}: {
  layout: subgraphs.Layout;
  value: subgraphs.SubgraphName | null;
  onChange: (name: subgraphs.SubgraphName | null) => void;
}) {
  if (layout.kind === "whole") return null;
  const options = [
    { value: "", label: "All" },
    ...subgraphs
      .subgraphsOf(layout)
      .map((s) => ({ value: s.name, label: s.name, count: s.types })),
  ];
  // A value is "" or one of the layout's names, so subgraphParam reads it.
  const choose = (v: string) =>
    onChange(subgraphs.subgraphParam(layout, v || null));
  return (
    // The bar above a version's graph, here above every tab the filter reads.
    <div className="on-graph-bar">
      {layout.subgraphs.length <= SEGMENTED_MAX ? (
        <Segmented
          label="Subgraph"
          value={value ?? ""}
          onChange={choose}
          options={options}
        />
      ) : (
        <FilterSelect
          label="Subgraph"
          value={value ?? ""}
          onChange={choose}
          options={options.map(({ value, label }) => ({ value, label }))}
        />
      )}
    </div>
  );
}
