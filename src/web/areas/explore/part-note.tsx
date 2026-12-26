import { Fragment } from "react";
import type { FoundryOntology } from "../../../shared/wfe";
import { cx } from "../../kit";
import { useWorkspace } from "../../ui";
import { subgraphHue } from "../ontology/plan-model";
import { readsPart } from "../workspace/access-model";
import { useReadsPart } from "./graph-reader";

/**
 * One quiet line on a page of an ontology its reader holds only part of: what
 * it shows is what the sources shared with them hold. Nothing for anyone else.
 */
export function PartNote() {
  return useReadsPart() ? (
    <p className="hf-part-note" role="note">
      You can read part of this ontology: what the sources shared with you hold.
      Some records and values may not appear.
    </p>
  ) : null;
}

/**
 * The subgraphs someone who reads part of `ontology` reads, "You read:
 * billing", each with its hue: those its answer lists, which for such a
 * reader are the subgraphs their subgraph grants give anything of. Nothing
 * for anyone else, or for one told of no subgraph (source grants alone).
 * The Explorer's panel and Ask's bar show it.
 */
export function ReadSubgraphs({
  ontology,
  className,
}: {
  ontology: FoundryOntology;
  className?: string;
}) {
  const me = useWorkspace();
  const names = (ontology.subgraphs || []).map((s) => s.name);
  if (!names.length || !readsPart(me, ontology)) return null;
  return (
    <span className={cx("hf-read-subgraphs", className)} role="note">
      You read:{" "}
      {names.map((n, i) => (
        <Fragment key={n}>
          {i > 0 && ", "}
          <span className="hf-read-subgraph">
            <span
              className="hf-read-hue"
              aria-hidden
              style={{ background: subgraphHue(names, n) }}
            />
            <span className="hf-mono">{n}</span>
          </span>
        </Fragment>
      ))}
    </span>
  );
}
