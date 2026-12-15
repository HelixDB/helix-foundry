import { useQuery } from "@tanstack/react-query";
import { Button, KeyValue, Panel } from "../../kit";
import { useWorkspace } from "../../ui";
import { limitGroups } from "./limits";
import { usageQuery } from "./usage";

/**
 * Settings › Limits (hosted): the workspace's monthly caps and the fixed
 * limits every workspace has, read-only, a panel per group (limits.ts),
 * from the usage query Settings › Usage reads too. Until they are read the
 * values are dashes; when they can't be, it says so with Retry, and an
 * answer without the fixed limits says so.
 */
export function LimitsPage() {
  const { id } = useWorkspace(),
    query = useQuery(usageQuery(id));
  return (
    <>
      {!query.data && query.isError && (
        <p role="alert" className="hf-form-error">
          Couldn’t load the limits. {query.error.message}{" "}
          <Button
            size="sm"
            variant="ghost"
            onClick={() => void query.refetch()}
          >
            Retry
          </Button>
        </p>
      )}
      {query.data && !query.data.limits && (
        <p className="wk-note" role="status">
          Helix doesn’t report its fixed limits here yet: only the monthly caps
          show.
        </p>
      )}
      <p className="wk-note">
        Every workspace has these. Monthly caps start again on the first of each
        month (UTC); work past a limit is refused or stops, saying which.
      </p>
      {limitGroups(query.data?.limits, query.data?.usage).map((g) => (
        <Panel key={g.label} title={g.label}>
          <KeyValue
            columns={2}
            items={g.rows.map((r) => ({
              label: r.label,
              value: r.value,
              hint: r.hint,
            }))}
          />
        </Panel>
      ))}
    </>
  );
}
