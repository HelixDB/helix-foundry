import "./plan.css";
import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Split } from "lucide-react";
import type { AdviseOntologyPlanRequest } from "../../../shared/wfe";
import { useWorkspace } from "../../ui";
import { Callout } from "./parts";
import { adviceText } from "./plan-forms";
import { planQueries } from "./queries";

// The advice on planning subgraphs for a goal (AdviseOntologyPlan), on
// Generate and the new-ontology wizard's review: asked once a goal and its
// sources have stopped changing for a moment, once per goal and sources
// (the query is keyed by both, kept for the page's life), never without a
// goal, and shown only when it suggests planning. It never changes the
// mode: the person chooses.

/** How long a goal and its sources hold still before the advice is asked. */
export const SETTLE_MS = 800;

/**
 * `request` once it has held still for SETTLE_MS, compared by value (a new
 * object with the same goal and sources is the same); null while it is
 * null.
 */
function useSettled(
  request: AdviseOntologyPlanRequest | null,
): AdviseOntologyPlanRequest | null {
  const key = request && JSON.stringify(request);
  const [settled, setSettled] = useState<string | null>(null);
  useEffect(() => {
    if (key === null) return setSettled(null);
    const t = setTimeout(() => setSettled(key), SETTLE_MS);
    return () => clearTimeout(t);
  }, [key]);
  return settled === key && settled !== null
    ? (JSON.parse(settled) as AdviseOntologyPlanRequest)
    : null;
}

/**
 * The advice's callout for `request` (adviceRequest: null without a goal):
 * nothing until it is asked, when it suggests one draft, or when it can't
 * be had (the WFE answers one draft then; a refused call says nothing).
 */
export function PlanAdvice({
  request,
}: {
  request: AdviseOntologyPlanRequest | null;
}) {
  const { id } = useWorkspace();
  const settled = useSettled(request);
  const advice = useQuery({
    ...planQueries.advice(id, settled ?? { goal: "" }),
    enabled: settled !== null,
  });
  const text = settled ? adviceText(advice.data) : null;
  if (!text) return null;
  return (
    <Callout icon={Split} tone="muted" title="Plan subgraphs?" text={text} />
  );
}
