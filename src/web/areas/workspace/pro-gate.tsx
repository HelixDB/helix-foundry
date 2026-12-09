import "./workspace.css";
import { useEffect } from "react";
import { Sparkles } from "lucide-react";
import { trackEvent } from "../../analytics";
import { ButtonLink, cx, usePreview } from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { PLAN_PRICE, TIER_NAME } from "./plan";

export { isProRequired } from "./plan";

/**
 * Where the WFE enforces Foundry Pro (or Max, with `tier`): say what needs it
 * and how to get it.
 * Show it beside a Pro-only choice (a connector kind with `available: false`)
 * or in place of an error for which isProRequired(error) is true. The WFE
 * passes Max wherever it passes Pro, so a Max workspace never sees it.
 *
 * @example
 * <ProGate feature="PostgreSQL connectors" />
 * <ProGate feature="People enrichment" title="People enrichment needs Foundry Pro" pitch="Pro looks up …" />
 * <ProGate tier="max" feature="Change data capture" title="Change data capture needs Foundry Max" pitch="…" compact />
 */
export function ProGate({
  feature,
  title,
  pitch,
  compact,
  className,
  tier = "pro",
}: {
  // What needs Pro, plural: "PostgreSQL connectors".
  feature: string;
  // In place of "<feature> need Foundry Pro", and of the pitch to owners
  // and admins (which names the connectors Pro adds).
  title?: string;
  pitch?: string;
  // One line, for inside a form or a card.
  compact?: boolean;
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
      className={cx("wk-pro-gate", compact && "is-compact", className)}
    >
      <Sparkles size={16} className="wk-pro-gate-icon" aria-hidden />
      <div className="wk-pro-gate-text">
        <strong>{title ?? `${feature} need Foundry ${TIER_NAME[tier]}`}</strong>
        {!compact && (
          <p>
            {canManage(role)
              ? (pitch ??
                `Pro adds database, warehouse and storage connections to ${name} for ${PLAN_PRICE.pro} a month.`)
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
