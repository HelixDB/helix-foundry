import { useQueryClient, type QueryKey } from "@tanstack/react-query";
import { DatabaseZap, LoaderCircle } from "lucide-react";
import type { ReactNode } from "react";
import { Button, EmptyState } from "../../kit";
import { ContactHelix } from "../../shell/feedback";
import { Callout } from "../ontology/parts";
import { useOntology } from "../ontology/scope";

// What a read of an ontology's database shows in place of its error while
// the database is still starting (startingOf in ./reads.ts): calm words and
// a Retry, while the query retries by itself (readOptions). A callout for a
// page or a panel; inline for a line within one. The explorer has its own
// card in its canvas (explorer/ExplorerStates.tsx StartingState). And while
// its queries are paused (isPaused), that they are (the explorer's:
// PausedState).

export function DatabaseStarting({
  queryKey,
  inline = false,
}: {
  /** The starting read's query. */
  queryKey: QueryKey;
  inline?: boolean;
}) {
  const { ontology } = useOntology();
  const client = useQueryClient();
  const name = ontology.databaseName
    ? `the ${ontology.databaseName} database`
    : "the database";
  // The query is waiting to retry: a refetch would only join that wait, so
  // Retry starts it over and it reads now.
  const retry = (
    <Button
      size="sm"
      variant={inline ? "ghost" : "secondary"}
      onClick={() => void client.resetQueries({ queryKey, exact: true })}
    >
      Retry
    </Button>
  );
  if (inline)
    return (
      <p role="status" className="on-muted">
        Your new database is starting. The page updates automatically. {retry}
      </p>
    );
  return (
    <Callout
      icon={LoaderCircle}
      live
      title="Your new database is starting"
      text={`Starting ${name} may take a few minutes. The page updates automatically.`}
      action={retry}
    />
  );
}

/**
 * What a page shows in place of a database whose queries are paused: no
 * reason and no Retry, since only Helix resumes them. `then` is what to do
 * once it has (a failed load's Load again).
 */
export function DatabasePaused({ then }: { then?: ReactNode }) {
  return (
    <EmptyState
      icon={DatabaseZap}
      title="Queries on this database are paused"
      text="Contact Helix to turn them back on."
      action={
        <>
          <ContactHelix />
          {then}
        </>
      }
    />
  );
}
