import "./decisions.css";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { FilterSelect } from "../../kit";
import { useWorkspace } from "../../ui";
import { findingQueries } from "./api";
import {
  OPEN_STATUSES,
  coverageText,
  huntLastText,
  type Finding,
  type Goal,
} from "./model";
import { decisionsPaths as paths } from "./paths";
import { Words } from "./proof";

// The Leads tab: the leads of the hunt goals, filtered by goal. Above the
// list, the goal's hunt in a line: how its last pass went, how much of what
// matched has any success recorded, and its miss pattern (the insight its
// leads' dismissals and successes add up to). A lead's row names its
// subject as the load read it, as text.

/** A lead's subject, as text (its label as read: untrusted, never a link built from it). */
export function LeadSubject({ f }: { f: Finding }) {
  if (f.kind !== "lead") return null;
  return (
    <span className="dd-row-subject">{f.subject.label || f.subject.id}</span>
  );
}

export function LeadsHeader({
  ontologyId,
  goals,
  goalId,
  onGoal,
}: {
  ontologyId: string;
  goals: readonly Goal[];
  goalId?: string;
  onGoal: (id: string) => void;
}) {
  const { id: ws } = useWorkspace();
  const hunts = goals.filter((g) => g.kind === "hunt" && !g.archived);
  const goal = hunts.find((g) => g.id === goalId);
  const pattern = useQuery({
    ...findingQueries.list(ws, ontologyId, {
      kind: "insight",
      goalId: goalId ?? "",
      status: OPEN_STATUSES,
    }),
    enabled: !!goal,
  });
  const miss = pattern.data?.findings.find((f) => f.base.family === "hunt");
  const last = goal?.kind === "hunt" ? goal.last : undefined;
  if (!hunts.length) return null;
  return (
    <div className="dd-leads-head">
      {hunts.length > 1 || goal ? (
        <FilterSelect
          label="Goal"
          value={goalId ?? ""}
          onChange={onGoal}
          options={[
            { value: "", label: "Every hunt" },
            ...hunts.map((g) => ({ value: g.id, label: g.text.slice(0, 80) })),
          ]}
        />
      ) : null}
      {goal && (
        <div className="dd-hunt">
          <p>{goal.text}</p>
          <p className="on-muted">
            {huntLastText(last)}
            {coverageText(last) && ` · ${coverageText(last)}`}
          </p>
          {miss && (
            <p>
              <Link
                to={paths.finding(ontologyId, miss.base.fingerprint, {
                  tab: "leads",
                  goalId: goal.id,
                })}
              >
                <Words segments={miss.base.segments} />
              </Link>
            </p>
          )}
        </div>
      )}
    </div>
  );
}
