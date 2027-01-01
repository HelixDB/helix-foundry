import "./usage.css";
import { useQuery } from "@tanstack/react-query";
import { Panel, SkeletonText } from "../../kit";
import { cx } from "../../kit/util";
import { LoadFailed, useWorkspace } from "../../ui";
import { Meter } from "./meter";
import { planQuery, planSummary } from "./plan";
import { AllowanceActions, useAllowance } from "./allowance";
import { aiUsage, saysAiUsed, usageQuery } from "./usage";
import { paths } from "../../paths";
import { Navigate } from "react-router-dom";

/**
 * Settings › Usage (hosted): how much of the AI its plan includes the
 * workspace has used, as one bar with its percent and the day it starts
 * over, then the part each kind of work used, as a plain table. Never an
 * amount: the WFE sends none. Once it is used up, what has stopped and what
 * the reader can do is said here too, however the banner was put away. A plan
 * that can't be read says so calmly, as nothing is stopped by it; where there
 * is nothing to say at all (saysAiUsed) this is no page, and Limits opens.
 */
export function UsagePage() {
  const { id } = useWorkspace(),
    usage = useQuery(usageQuery(id)),
    plan = planSummary(useQuery(planQuery(id)).data),
    ai =
      usage.data?.ai &&
      aiUsage(usage.data.ai, plan.state === "trial" ? plan.endsAt : null),
    { words } = useAllowance();
  if (usage.data && !saysAiUsed(usage.data))
    return <Navigate to={paths.settings("limits")} replace />;
  if (!ai)
    return (
      <Panel title="AI usage">
        {usage.isPending ? (
          <SkeletonText lines={4} />
        ) : usage.isError ? (
          <LoadFailed
            what="your usage"
            error={usage.error}
            retry={usage.refetch}
          />
        ) : (
          <p className="wk-note" role="status">
            How much AI this workspace has used can’t be read right now. Nothing
            is stopped by it: questions, loads and agents go on as usual.
          </p>
        )}
      </Panel>
    );
  return (
    <Panel
      title={ai.title}
      actions={ai.until && <span className="wk-note">{ai.until}</span>}
    >
      <div className="wk-usage-bar">
        <Meter
          label={ai.title}
          fill={ai.fill}
          level={ai.usedUp && !ai.ownKey ? "full" : "room"}
          said={ai.usedUp ? "All used" : `${ai.used} used`}
        />
        <strong
          className={cx("wk-usage-used", ai.usedUp && !ai.ownKey && "is-full")}
        >
          {ai.usedUp ? "All used" : `${ai.used} used`}
        </strong>
      </div>
      {words && (
        <div className="wk-allowance">
          <p>{words}</p>
          <AllowanceActions />
        </div>
      )}
      {ai.ownKey && (
        <p className="wk-note">
          Work now runs on your own model key and isn’t counted here.
        </p>
      )}
      {ai.shares.length > 0 ? (
        <table className="wk-usage-table">
          <caption className="hf-sr-only">AI used by each kind of work</caption>
          <thead>
            <tr>
              <th scope="col">Work</th>
              <th scope="col">Used</th>
            </tr>
          </thead>
          <tbody>
            {ai.shares.map((s) => (
              <tr key={s.work}>
                <th scope="row">
                  {s.label}
                  {s.hint && <small>{s.hint}</small>}
                </th>
                <td>{s.used}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <p className="wk-note">
          Nothing used yet. Questions, loads, drafts and agents will show here.
        </p>
      )}
    </Panel>
  );
}
