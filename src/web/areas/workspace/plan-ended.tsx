import "./workspace.css";
import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { CreditCard } from "lucide-react";
import { SELF_HOSTED } from "../../../shared/deployment";
import { onPlanEnded } from "../../api";
import { Button, ButtonLink, Dialog, EmptyState, Page, cx } from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import {
  endedNotice,
  planKey,
  planQuery,
  planSummary,
  trialLeft,
  type EndedWhy,
  type PlanSummary,
} from "./plan";

// What the app says of the workspace's plan outside Settings › Plan: a
// trial's days at the sidebar's foot, and, once a plan has ended, that
// Foundry has stopped and how to start it again, in place of what would
// start work.

/**
 * Where the workspace stands with its plan, read as it opens (main.tsx).
 * Undefined until it is read, when it can't be, for a restricted member (who
 * can't read it) and on an install, which sells none.
 */
export function usePlan(): PlanSummary | undefined {
  const { id, grantee } = useWorkspace();
  const { data } = useQuery({
    ...planQuery(id),
    enabled: !SELF_HOSTED && !!id && !grantee,
  });
  return data && planSummary(data);
}

/** Why the workspace's plan ended; undefined while it may start work. */
export function usePlanEnded(): EndedWhy | undefined {
  const plan = usePlan();
  return plan?.state === "ended" ? plan.why : undefined;
}

/**
 * The plan in a line, at the sidebar's foot: a trial's days left, that
 * Foundry has stopped, or, refused a trial, that there is no plan. Owners
 * and admins open the plan page from it.
 */
export function PlanLine() {
  const { role } = useWorkspace(),
    plan = usePlan();
  if (plan?.state !== "trial" && plan?.state !== "ended") return null;
  const { text, soon } =
      plan.state === "trial"
        ? trialLeft(plan.endsAt)
        : {
            text:
              plan.why.kind === "trialOver" || plan.why.kind === "paidOver"
                ? "Foundry has stopped"
                : "No Foundry plan yet",
            soon: true,
          },
    className = cx("wk-plan-line", soon && "is-soon");
  return canManage(role) ? (
    <Link className={className} to={paths.settings("billing")}>
      {soon ? `${text}. ` : text}
      {soon && <span>Add a card</span>}
    </Link>
  ) : (
    <p className={className}>{text}</p>
  );
}

const AddCard = ({ onClick }: { onClick?: () => void }) => (
  <ButtonLink
    variant="primary"
    icon={CreditCard}
    to={paths.settings("billing")}
    onClick={onClick}
  >
    Add a card
  </ButtonLink>
);

/**
 * In place of a composer once the plan has ended: why, and a way to start
 * again.
 */
export function PlanEnded({ why }: { why: EndedWhy }) {
  const ws = useWorkspace(),
    { title, text } = endedNotice(why, ws);
  return (
    <div role="note" className="wk-plan-ended">
      <div>
        <strong>{title}</strong>
        <p>{text}</p>
      </div>
      {canManage(ws.role) && <AddCard />}
    </div>
  );
}

/** In place of a page that only starts work, once the plan has ended. */
export function PlanEndedPage({ why }: { why: EndedWhy }) {
  const ws = useWorkspace(),
    { title, text } = endedNotice(why, ws);
  return (
    <Page width="narrow">
      <h1 className="hf-sr-only">Your plan</h1>
      <EmptyState
        size="lg"
        icon={CreditCard}
        title={title}
        text={text}
        action={canManage(ws.role) && <AddCard />}
      />
    </Page>
  );
}

/**
 * Says so when the WFE refuses an action because the plan has ended,
 * whichever page asked, and reads the plan again, so the app follows it. A
 * restricted member, who can't read the plan, gets the refusal's own words.
 */
export function PlanRefused() {
  const ws = useWorkspace(),
    qc = useQueryClient(),
    why = usePlanEnded();
  const [refusal, setRefusal] = useState<string | null>(null);
  useEffect(
    () =>
      onPlanEnded((message) => {
        setRefusal(message);
        void qc.invalidateQueries({ queryKey: planKey(ws.id) });
      }),
    [qc, ws.id],
  );
  if (refusal === null) return null;
  const { title, text } = why
      ? endedNotice(why, ws)
      : { title: "This workspace needs a Foundry plan", text: refusal },
    close = () => setRefusal(null),
    manager = canManage(ws.role) && !ws.grantee;
  return (
    <Dialog
      size="sm"
      title={title}
      description={text}
      onClose={close}
      footer={
        <>
          <Button onClick={close}>{manager ? "Not now" : "Close"}</Button>
          {manager && <AddCard onClick={close} />}
        </>
      }
    />
  );
}
