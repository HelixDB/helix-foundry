import "./workspace.css";
import { useEffect } from "react";
import { Sparkles } from "lucide-react";
import { trackEvent } from "../../analytics";
import { ButtonLink, cx, usePreview } from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { TIER_NAME } from "./plan";

export { isProRequired } from "./plan";

/**
 * Where the WFE enforces Foundry Pro (or Max, with `tier`): say what needs it
 * and how to get it.
 * Show it beside the choice that needs the plan, or in place of an error for
 * which isProRequired(error) is true. The WFE passes Max wherever it passes
 * Pro, so a Max workspace never sees it.
 *
 * @example
 * <ProGate feature="People enrichment" title="People enrichment needs Foundry Pro" pitch="Pro looks up …" />
 * <ProGate tier="max" feature="Change data capture" title="Change data capture needs Foundry Max" />
 */
export function ProGate({
  feature,
  title,
  pitch,
  className,
  tier = "pro",
}: {
  // What needs the plan, as analytics names it.
  feature: string;
  title: string;
  // What the plan adds, as owners and admins read it. Without it the gate is
  // one line, for inside a form.
  pitch?: string;
  className?: string;
  // The plan that grants it; Max grants everything Pro does.
  tier?: "pro" | "max";
}) {
  const { role, name } = useWorkspace(),
    preview = usePreview();
  useEffect(() => {
    if (!preview) trackEvent("pro_gate_shown", { feature });
  }, [feature, preview]);
  return (
    <div
      role="note"
      className={cx("wk-pro-gate", !pitch && "is-compact", className)}
    >
      <Sparkles size={16} className="wk-pro-gate-icon" aria-hidden />
      <div className="wk-pro-gate-text">
        <strong>{title}</strong>
        {pitch && (
          <p>
            {canManage(role)
              ? pitch
              : `Ask an owner or admin of ${name} to upgrade it to ${TIER_NAME[tier]}.`}
          </p>
        )}
      </div>
      {canManage(role) && (
        <ButtonLink
          size="sm"
          variant="primary"
          to={paths.settings("billing")}
          className="wk-pro-gate-action"
        >
          Upgrade to {TIER_NAME[tier]}
        </ButtonLink>
      )}
    </div>
  );
}
