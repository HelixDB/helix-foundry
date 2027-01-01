import "./workspace.css";
import { useEffect } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Gauge } from "lucide-react";
import { FOUNDRY_AI_ALLOWANCE_USED } from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { errorText, onRefused, refusedFor } from "../../api";
import { Button, ButtonLink, usePreview, useStoredState } from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { usePlan } from "./plan-ended";
import { usageKey, usageQuery, usedUpText, workOf } from "./usage";

// What the app says once a workspace has used the AI its plan includes
// (hosted): where the WFE refuses work for it, and across the top of every
// page until it starts over. Nothing is said before it is used up.

/** Whether the WFE refused AI work because the workspace's is used up. */
export const isAllowanceUsed = (error: unknown) =>
  refusedFor(error, FOUNDRY_AI_ALLOWANCE_USED);

/**
 * What an owner or admin can do about it: a bigger plan, where there is one,
 * the workspace's own model key (an owner's, on a plan that is sold), and
 * what used it. Nothing for anyone else, whom the words tell who can.
 */
export function AllowanceActions() {
  const { role, grantee } = useWorkspace(),
    plan = usePlan();
  if (!canManage(role) || grantee) return null;
  const tier = plan && "tier" in plan ? plan.tier : undefined,
    ownKey = role === "owner" && (!!tier || plan?.state === "trial");
  return (
    <span className="wk-allowance-actions">
      {tier !== "max" && (
        <ButtonLink size="sm" variant="primary" to={paths.settings("billing")}>
          {plan?.state === "trial" ? "Choose a plan" : "Upgrade"}
        </ButtonLink>
      )}
      {ownKey && (
        <ButtonLink
          size="sm"
          variant={tier === "max" ? "primary" : "secondary"}
          to={paths.settings("ai")}
        >
          Add your own key
        </ButtonLink>
      )}
      <ButtonLink size="sm" variant="ghost" to={paths.settings("usage")}>
        See usage
      </ButtonLink>
    </span>
  );
}

/**
 * In place of an error for which isAllowanceUsed(error) is true: the WFE's
 * own words for whoever reads them (what stopped, when it starts again and
 * what they can do), and what does it. <AiRefusal/> shows it.
 */
export function AllowanceRefusal({ error }: { error: unknown }) {
  return (
    <div role="alert" className="wk-allowance">
      <p>{errorText(error)}</p>
      <AllowanceActions />
    </div>
  );
}

/**
 * Across the top of every page while the workspace's AI is used up, the same
 * words, until Later hides it in this browser for the period (main.tsx, on
 * the hosted site). It reads how much is used again when a refusal says it
 * has run out meanwhile. A restricted member, who can't read it, is told by
 * the refusal alone.
 */
export function AllowanceBanner() {
  const { id, role, grantee } = useWorkspace(),
    qc = useQueryClient(),
    preview = usePreview(),
    plan = usePlan(),
    ai = useQuery({ ...usageQuery(id), enabled: !grantee }).data?.ai;
  const [later, setLater] = useStoredState(
    `foundry.ai-used.later.v1:${id}`,
    "",
  );
  useEffect(
    () =>
      onRefused(FOUNDRY_AI_ALLOWANCE_USED, (_, path) => {
        trackEvent("ai_allowance_refused", { work: workOf(path) });
        void qc.invalidateQueries({ queryKey: usageKey(id) });
      }),
    [qc, id],
  );
  const period = ai?.resetsAt || ai?.period || "",
    shown =
      !!ai?.usedUp &&
      !ai.ownKey &&
      !!plan &&
      plan.state !== "ended" &&
      later !== period;
  useEffect(() => {
    if (shown && !preview) trackEvent("ai_allowance_banner_shown");
  }, [shown, preview]);
  if (!shown) return null;
  return (
    <div
      className="wk-allowance-banner"
      role="region"
      aria-label="This workspace’s AI is used up"
    >
      <Gauge size={16} aria-hidden />
      <p>{usedUpText(ai, plan, role)}</p>
      <AllowanceActions />
      <Button size="sm" variant="ghost" onClick={() => setLater(period)}>
        Later
      </Button>
    </div>
  );
}
