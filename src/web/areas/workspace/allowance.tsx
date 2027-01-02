import "./workspace.css";
import { useEffect } from "react";
import { useLocation } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Gauge } from "lucide-react";
import { SELF_HOSTED } from "../../../shared/deployment";
import { FOUNDRY_AI_ALLOWANCE_USED } from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { errorText, onRefused, refusedFor } from "../../api";
import { Button, ButtonLink, usePreview, useStoredState } from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { usePlan } from "./plan-ended";
import {
  tooLittleLeft,
  usageKey,
  usageQuery,
  usedUpText,
  workOf,
} from "./usage";

// What the app says once a workspace has used the AI its plan includes
// (hosted): where the WFE refuses work for it, where work it stopped says why,
// and across the top of every page until it starts over. Nothing is said
// before it is used up.

/** Whether the WFE refused AI work because the workspace's is used up. */
export const isAllowanceUsed = (error: unknown) =>
  refusedFor(error, FOUNDRY_AI_ALLOWANCE_USED);

/**
 * How much AI the workspace has used (`ai`), and, while it is used up and new
 * work is refused for it, what to say of that to whoever is reading (`words`:
 * "" otherwise). Nothing is read for a restricted member, who can't, nor on
 * an install, which has none of it.
 */
export function useAllowance(options: { fresh?: boolean } = {}) {
  const { id, role, grantee } = useWorkspace(),
    plan = usePlan(),
    { data } = useQuery({
      ...usageQuery(id),
      enabled: !SELF_HOSTED && !grantee,
      // Near its end it is read again, so that it ran out shows within a
      // minute, whoever used the last of it.
      refetchInterval: (q) =>
        (q.state.data?.ai?.usedPermille || 0) >= 900 ? 60_000 : false,
      ...(options.fresh && { refetchOnMount: "always" as const }),
    }),
    ai = data?.ai;
  return {
    ai,
    words:
      ai?.usedUp && !ai.ownKey && plan && plan.state !== "ended"
        ? usedUpText(ai, plan, role)
        : "",
  };
}

/**
 * What an owner or admin can do about it: a bigger plan, where there is one,
 * the workspace's own model key (an owner's, on a plan that is sold), and
 * what used it (but on the page that says so). Nothing for anyone else, whom
 * the words tell who can.
 * `onNavigate` runs on every link (a phone's drawer closes).
 */
export function AllowanceActions({ onNavigate }: { onNavigate?: () => void }) {
  const { role, grantee } = useWorkspace(),
    { pathname } = useLocation(),
    plan = usePlan();
  if (!canManage(role) || grantee) return null;
  const tier = plan && "tier" in plan ? plan.tier : undefined,
    ownKey = role === "owner" && (!!tier || plan?.state === "trial");
  return (
    <span className="wk-allowance-actions">
      {tier !== "max" && (
        <ButtonLink
          size="sm"
          variant="primary"
          to={paths.settings("billing")}
          onClick={onNavigate}
        >
          {plan?.state === "trial" ? "Add a card" : "Upgrade"}
        </ButtonLink>
      )}
      {ownKey && (
        <ButtonLink
          size="sm"
          variant={tier === "max" ? "primary" : "secondary"}
          to={paths.settings("ai")}
          onClick={onNavigate}
        >
          Add your own key
        </ButtonLink>
      )}
      {pathname !== paths.settings("usage") && (
        <ButtonLink
          size="sm"
          variant="ghost"
          to={paths.settings("usage")}
          onClick={onNavigate}
        >
          See usage
        </ButtonLink>
      )}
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
 * In place of `text`, why work stopped or waits, where the workspace's AI had
 * run out (stoppedByAllowance; <SettingsLinked/> shows it): while it is still
 * used up, what this reader can do now rather than what was so when the work
 * stopped, and what does it; once there is more, that the work can go on, by
 * itself where it does (`resumes`).
 */
export function AllowanceStopped({
  text,
  resumes = false,
  onNavigate,
}: {
  text: string;
  resumes?: boolean;
  onNavigate?: () => void;
}) {
  const { ai, words } = useAllowance({ fresh: true });
  if (words)
    return (
      <>
        {words}
        {resumes && " It goes on by itself once there is more."}
        <AllowanceActions onNavigate={onNavigate} />
      </>
    );
  if (tooLittleLeft(text))
    return (
      <>
        {text}
        <AllowanceActions onNavigate={onNavigate} />
      </>
    );
  return ai && (!ai.usedUp || ai.ownKey)
    ? `This workspace had used its AI. There is more now, ${resumes ? "and this goes on by itself." : "so you can try again."}`
    : text;
}

/**
 * Across the top of every page but Settings › Usage, which says it itself,
 * while the workspace's AI is used up, the same words, until Later hides it in
 * this browser for the period (main.tsx, on the hosted site). It reads how
 * much is used again when a refusal says it has run out meanwhile. A
 * restricted member, who can't read it, is told by the refusal alone.
 */
export function AllowanceBanner() {
  const { id } = useWorkspace(),
    { pathname } = useLocation(),
    qc = useQueryClient(),
    preview = usePreview(),
    { ai, words } = useAllowance();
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
    shown = !!words && later !== period && pathname !== paths.settings("usage");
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
      <p>{words}</p>
      <AllowanceActions />
      <Button size="sm" variant="ghost" onClick={() => setLater(period)}>
        Later
      </Button>
    </div>
  );
}
