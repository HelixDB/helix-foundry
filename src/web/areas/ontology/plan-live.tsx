import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { ListChecks, LoaderCircle, TriangleAlert } from "lucide-react";
import type * as wfe from "../../../shared/wfe";
import { sentence } from "../../api";
import { ButtonLink, formatRelative, plural } from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { SettingsLinked } from "../workspace/ai-gate";
import { Callout } from "./parts";
import { laneSummary, liveHoldLine, planPolls } from "./plan-edit";
import { holdCopy, planLanes, planReason } from "./plan-model";
import { planQueries } from "./queries";
import { useOntology } from "./scope";

// An ontology's live subgraph plan (FoundryOntology.livePlan) where it
// isn't the page: the overview's and the setup flow's callout, and what
// keeps the other writers (Generate, the Edit tab's Preview and Create,
// the split editor's Check and Propose, a suggestion's Add) from starting
// while it runs or holds, which the WFE refuses
// (FOUNDRY_SUBGRAPH_PLAN_LIVE).

const PLAN_POLL_MS = 3000;

/**
 * The ontology's plan while it runs or holds, which nothing else may
 * write over; undefined otherwise (none, or only proposed).
 */
export function usePlanLive(): wfe.FoundryOntologyLivePlan | undefined {
  const plan = useOntology().ontology.livePlan;
  return plan && (plan.state === "running" || plan.state === "holding")
    ? plan
    : undefined;
}

/** A refusal because a subgraph plan runs or holds on the ontology. */
export const isPlanLive = (error: unknown) =>
  planReason(error) === "FOUNDRY_SUBGRAPH_PLAN_LIVE";

/**
 * Why an action that writes a version is off: a plan runs or holds, with
 * its link. Without the plan known yet (a refusal before the ontology's
 * read caught up), its overview, which shows it.
 */
export function PlanLiveNote({
  plan,
}: {
  plan: wfe.FoundryOntologyLivePlan | undefined;
}) {
  const { id: o } = useOntology();
  return (
    <p className="on-muted" role="status">
      A subgraph plan is running:{" "}
      <Link to={plan ? paths.plan(o, plan.id) : paths.ontology(o)}>
        open it
      </Link>
      .
    </p>
  );
}

/**
 * The ontology's live plan as a callout, linking to it: proposed, that it
 * waits for review; running, its lanes in a line; holding, what its hold
 * says (holdCopy). It reads the plan, every 3 s while it runs; until then,
 * what the ontology says of it.
 */
export function PlanCallout({
  plan: live,
}: {
  plan: wfe.FoundryOntologyLivePlan;
}) {
  const { id, role } = useWorkspace(),
    { id: o } = useOntology();
  const plan = useQuery({
    ...planQueries.plan(id, o, live.id),
    refetchInterval: (q: { state: { data?: wfe.OntologyPlanResponse } }) =>
      planPolls(q.state.data?.plan ?? undefined) ? PLAN_POLL_MS : false,
  }).data?.plan;
  const manages = canManage(role),
    open = (
      <ButtonLink size="sm" to={paths.plan(o, live.id)}>
        {live.state === "proposed" && manages
          ? "Review the plan"
          : "Open the plan"}
      </ButtonLink>
    );
  if (live.state === "proposed") {
    const n = plan?.plan?.entries.length;
    return (
      <Callout
        icon={ListChecks}
        title="Review the subgraph plan"
        text={`${n ? `${plural(n, "subgraph")}, proposed` : "Proposed"}${plan?.createdAt ? ` ${formatRelative(plan.createdAt)}` : ""}. Nothing is drafted until ${manages ? "you confirm it" : "an owner or admin confirms it"}.`}
        action={open}
      />
    );
  }
  const hold = plan && holdCopy(plan);
  if (live.state === "holding" || hold) {
    const failed = hold?.kind === "failed" || hold?.kind === "refused";
    const text = hold ? (
      hold.settingsLinked ? (
        <SettingsLinked text={sentence(hold.text)} />
      ) : (
        hold.text
      )
    ) : (
      liveHoldLine(live) || "It waits for a person."
    );
    return (
      <Callout
        icon={failed ? TriangleAlert : ListChecks}
        tone={failed ? "danger" : undefined}
        title={
          hold?.kind === "pausing"
            ? "Pausing the subgraph plan"
            : failed
              ? "The subgraph plan stopped"
              : "The subgraph plan is waiting"
        }
        text={
          <>
            {text}
            {!manages &&
              !!hold?.actions.length &&
              " An owner or admin can continue it."}
          </>
        }
        action={open}
      />
    );
  }
  return (
    <Callout
      icon={LoaderCircle}
      live
      title="Drafting subgraphs"
      text={`${
        plan
          ? laneSummary(planLanes(plan))
          : live.entryName
            ? `Drafting ${live.entryName}.`
            : "Each subgraph is drafted in its turn."
      } The plan runs on its own.`}
      action={open}
    />
  );
}
