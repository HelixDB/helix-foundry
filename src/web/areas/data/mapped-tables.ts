import { useQueries, useQuery } from "@tanstack/react-query";
import { useWorkspace } from "../../ui";
import { agentSourceId, connectorTablesMapped } from "../ontology/model";
import { ontologyQueries } from "../ontology/queries";

// Which ontologies' current versions map tables of a connection: what
// deleting it and leaving tables out warn about. A mapped table that leaves
// the workspace fails the version's loads and automatic refreshes for good,
// naming it, while the current load serves on. Each ontology's current
// version is read (versions are immutable, so the reads are shared and
// cached) only while `tables` names some.

/** One ontology whose current version maps some of the tables asked about. */
export type TableMappingRow = {
  ontology: string;
  version?: number;
  tables: string[];
};

/**
 * The ontologies whose current versions map any of `tables` of connector
 * `connectorId`, named by `name`; none while `tables` is empty or the
 * versions are still being read.
 */
export function useTableMappings(
  connectorId: string,
  tables: readonly string[],
  name: (ontologyId: string) => string,
): TableMappingRow[] {
  const { id } = useWorkspace(),
    on = tables.length > 0;
  const list = useQuery({ ...ontologyQueries.list(id), enabled: on });
  const current = on
    ? (list.data?.ontologies || []).filter((o) => o.currentVersionId)
    : [];
  const versions = useQueries({
    queries: current.map((o) =>
      ontologyQueries.version(id, o.id, o.currentVersionId!),
    ),
  });
  const ids = useQuery({
    queryKey: [id, "connectors", connectorId, "agent-source-ids", ...tables],
    enabled: on,
    staleTime: Infinity,
    queryFn: async () =>
      new Map(
        await Promise.all(
          tables.map(
            async (t) => [await agentSourceId(connectorId, t), t] as const,
          ),
        ),
      ),
  });
  return current.flatMap((o, i) => {
    const version = versions[i]?.data?.version;
    if (!version || !ids.data) return [];
    const mapped = connectorTablesMapped(version, connectorId, ids.data);
    return mapped.length
      ? [{ ontology: name(o.id), version: version.version, tables: mapped }]
      : [];
  });
}
