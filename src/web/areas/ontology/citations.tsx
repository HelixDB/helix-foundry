import "./ask.css";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import type { EntityRef } from "../../../shared/foundry-read";
import type { FoundryQuestion } from "../../../shared/wfe";
import { cx } from "../../kit";
import { useWorkspace } from "../../ui";
import { useDocumentNames } from "../documents/documents-api";
import { readQueries } from "../explore/reads";
import { useGraphReader } from "../explore/graph-reader";
import type { Naming } from "../explore/naming";
import { useNaming } from "../explore/use-naming";
import type { CitationContext } from "./ask-model";
import { ontologyQueries } from "./queries";
import { useOntology } from "./scope";
import { useSources } from "./sources";

// What Ask's answers and the Decisions pages share to name and open a
// citation: the context a page needs for it (useCitations) and the chip
// that opens its page, or the step it came from.

/**
 * What a page needs to name and open a question's citations, and `named`:
 * the names the pages of `cited` give them, by refKey, read in the
 * background with one lookup in the question's load. Entity names and
 * result labels come from its steps and `named` (knownOf: `name`,
 * `result`), which the caller adds. `naming` is the load's version's, which
 * heads its visuals' columns.
 */
export function useCitations(
  q: Pick<FoundryQuestion, "loadId" | "versionId">,
  cited: readonly EntityRef[],
): Omit<CitationContext, "name" | "result"> & {
  named: ReadonlyMap<string, string>;
  naming: Naming;
} {
  const { id: ws } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    { access, reader } = useGraphReader(true);
  const loads = useQuery(ontologyQueries.loads(ws, o));
  const loadId = q.loadId || "";
  const versionId =
    q.versionId ||
    loads.data?.loads?.find((l) => l.id === loadId)?.versionId ||
    "";
  const { naming } = useNaming(versionId);
  // Through grants, the names are typed reads of the one load they cover:
  // a question asked of an earlier load names its entities as its steps do.
  const named = readQueries.names(ws, o, reader, loadId, cited, naming);
  const names = useQuery({
    ...named,
    enabled:
      named.enabled &&
      (access !== "grants" || loadId === ontology.currentLoad?.id),
  });
  // A citation names any document of the workspace, a connector's too.
  const docName = useDocumentNames(ws, "a document");
  const sources = useSources();
  return {
    named: names.data ?? new Map(),
    naming,
    ontologyId: o,
    loadId,
    ...(access === "grants" ? { shared: true as const } : {}),
    keyed: (type) => {
      const t = naming.types.get(type);
      return t ? t.key.length > 0 : undefined;
    },
    docName,
    table: (source) => {
      const t = sources.byAgentId(source);
      return t && { to: t.to, table: t.table, connector: t.connector };
    },
  };
}

/**
 * A citation's chip: a link to the page its target opens, or, with none, a
 * button that shows the step (`onShow`) the target came from. `children` is
 * what it reads (a source's number, a finding's value); `name` is its
 * accessible name and `title` its tooltip.
 */
export function CitationChip({
  children,
  name,
  title,
  to,
  onShow,
  className,
}: {
  children: ReactNode;
  name: string;
  title?: string;
  to?: string;
  onShow?: () => void;
  className?: string;
}) {
  if (to)
    return (
      <Link
        className={cx("ak-chip", className)}
        to={to}
        aria-label={name}
        title={title}
      >
        {children}
      </Link>
    );
  return (
    <button
      type="button"
      className={cx("ak-chip", className)}
      aria-label={name}
      title={title}
      disabled={!onShow}
      onClick={onShow}
    >
      {children}
    </button>
  );
}
