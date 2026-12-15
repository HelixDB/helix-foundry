import "./usage.css";
import { useQuery } from "@tanstack/react-query";
import { Button, Panel, cx } from "../../kit";
import { useWorkspace } from "../../ui";
import { usageQuery, usageView } from "./usage";

/**
 * Settings › Usage (hosted): this month's AI spend, its total, then a row
 * per task, its spend beside its cap and a meter of the cap, warning from
 * 80% (usage.ts). Until it is read the rows show dashes, so nothing moves
 * when it arrives; when it can't be read, it says so with Retry.
 */
export function UsagePage() {
  const { id } = useWorkspace(),
    usage = useQuery(usageQuery(id)),
    view = usageView(usage.data);
  return (
    <>
      {!usage.data && usage.isError && (
        <p role="alert" className="hf-form-error">
          Couldn’t load this month’s usage. {usage.error.message}{" "}
          <Button
            size="sm"
            variant="ghost"
            onClick={() => void usage.refetch()}
          >
            Retry
          </Button>
        </p>
      )}
      <Panel
        title="This month"
        subtitle={
          view.resets
            ? `AI spend by task. Caps start again on ${view.resets}.`
            : "AI spend by task."
        }
        actions={
          <strong className="wk-usage-total" aria-busy={usage.isPending}>
            {view.total}
          </strong>
        }
      >
        <ul className="wk-usage" aria-label="Spend by task">
          {view.rows.map((r) => (
            <li
              key={r.task}
              className={cx("wk-usage-row", r.within && "is-within")}
            >
              <span className="wk-usage-name">
                {r.label}
                <small>
                  {r.hint}
                  {r.held && `. ${r.held} held for questions running`}
                </small>
              </span>
              <span className="wk-usage-amount">
                {r.spent}
                {r.cap?.of && <small> {r.cap.of}</small>}
              </span>
              {r.cap && (
                <span
                  className={cx("wk-usage-bar", `is-${r.cap.level}`)}
                  role="meter"
                  aria-label={`${r.label} of its cap`}
                  aria-valuemin={0}
                  aria-valuemax={100}
                  aria-valuenow={Math.round(r.cap.fill * 100)}
                >
                  <span style={{ width: `${r.cap.fill * 100}%` }} />
                </span>
              )}
            </li>
          ))}
        </ul>
      </Panel>
      <p className="wk-note">
        Spend on your own model key counts too. Drafting an ontology records
        tokens, not dollars, so it has no row.
      </p>
    </>
  );
}
