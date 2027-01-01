import "./ask.css";
import "./ontology.css";
import { Suspense, lazy, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CornerDownRight, LoaderCircle } from "lucide-react";
import type { FoundryLoad, FoundryOntology } from "../../../shared/wfe";
import { errorText } from "../../api";
import { trackEvent } from "../../analytics";
import { ButtonLink, SkeletonText } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { recordQuestionAsked } from "../../shell/star-prompt";
import { useReadAccess } from "../explore/graph-reader";
import type { ReadAccess } from "../workspace/access-model";
import {
  AiRefusal,
  SettingsLinked,
  useAiConfigured,
} from "../workspace/ai-gate";
import { PlanEnded, usePlanEnded } from "../workspace/plan-ended";
import { startQuestions } from "./ask-model";
import { withLoad } from "./model";
import { askQuestion, ontologyQueries } from "./queries";
import { useOntology } from "./scope";

const InlineQuestion = lazy(() => import("./ask-inline"));

// Once a load is ready, asking about it is one click: the setup's Explore or
// ask step, the current load's page, a first draft's generation page once
// its load is ready, and Founder's new chat while the ontology has no
// question offer the questions its version was drafted to answer (or,
// without any, a few its schema answers: startQuestions), each asked about
// the load at once and answered here (./ask-inline.tsx), never as a turn of
// Founder's (no model spend but the question's). Beside them, Ask your own
// question (and, but on the load's page, Open the Explorer); Founder's chat
// has its composer instead. Who can't read the load's database gets only
// the links.

/**
 * Whether AskStart offers its one-click asks about `load`: once it is ready,
 * to who reads its database (whose project the ontology names: a member who
 * can't read that project gets it without `tenantId`) or holds it through
 * grants. Founder's page hides its suggestions' Questions tab only then.
 *
 * @example
 * asksInOneClick({ status: "ready" }, "database", { tenantId: "t" }); // true
 * asksInOneClick({ status: "ready" }, "database", {}); // false
 * asksInOneClick({ status: "ready" }, "none", { tenantId: "t" }); // false
 * asksInOneClick({ status: "writing" }, "grants", {}); // false
 */
export const asksInOneClick = (
  load: Pick<FoundryLoad, "status"> | undefined,
  access: ReadAccess,
  ontology: Pick<FoundryOntology, "tenantId">,
) =>
  (load?.status === "ready" || load?.status === "partial") &&
  access !== "none" &&
  (access !== "database" || !!ontology.tenantId);

type Asking =
  | { kind: "idle" }
  | { kind: "asking"; question: string }
  | { kind: "failed"; error: Error };

export function AskStart({
  load,
  where,
  asked,
  onAsked,
}: {
  load: Pick<FoundryLoad, "id" | "versionId" | "status" | "current">;
  where: "setup" | "load" | "generation" | "founder";
  // The question asked from here, once one is: the caller keeps it, so it
  // stays shown when the setup it was asked from ends.
  asked: string | null;
  onAsked: (questionId: string) => void;
}) {
  const { id: ws } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    access = useReadAccess(),
    qc = useQueryClient(),
    ended = usePlanEnded(),
    aiReady = useAiConfigured();
  const [asking, setAsking] = useState<Asking>({ kind: "idle" });
  const version = useQuery({
    ...ontologyQueries.version(ws, o, load.versionId || ""),
    enabled: !!load.versionId,
  });
  const start = startQuestions(version.data?.version);
  // Through grants, Ask reads the load; with neither, nothing is asked here.
  const canAsk = asksInOneClick(load, access, ontology);
  const ask = async (question: string) => {
    if (!start) return;
    setAsking({ kind: "asking", question });
    try {
      const r = await askQuestion(ws, o, {
        loadId: load.id,
        question,
        clientToken: crypto.randomUUID(),
      });
      trackEvent("start_question_asked", { where, source: start.source });
      void recordQuestionAsked();
      void qc.invalidateQueries({ queryKey: [ws, "ontology", o, "questions"] });
      setAsking({ kind: "idle" });
      onAsked(r.question.id);
    } catch (e) {
      setAsking({ kind: "failed", error: e as Error });
    }
  };
  const loadOf = load.current ? null : load.id;
  // Founder's chat has its own composer: without the questions, nothing.
  if (where === "founder" && (!canAsk || ended)) return null;
  if (canAsk && ended && !asked) return <PlanEnded why={ended} />;
  return (
    <section className="on-ask-start" aria-label="Ask about your data">
      {canAsk && (
        <>
          <p className="on-muted">
            {start?.source === "schema"
              ? "A few questions any load of this ontology answers. One click asks, and the answer shows here."
              : "The questions this version was drafted to answer. One click asks, and the answer shows here."}
          </p>
          {start ? (
            <div
              className="ak-suggestions"
              role="group"
              aria-label="Suggested questions"
            >
              {start.questions.map((q) => (
                <button
                  key={q}
                  type="button"
                  className="ak-suggestion"
                  disabled={asking.kind === "asking" || aiReady === false}
                  onClick={() => void ask(q)}
                >
                  {asking.kind === "asking" && asking.question === q ? (
                    <LoaderCircle size={14} className="hf-spin" aria-hidden />
                  ) : (
                    <CornerDownRight size={14} aria-hidden />
                  )}
                  <span>{q}</span>
                </button>
              ))}
            </div>
          ) : (
            version.isPending && !!load.versionId && <SkeletonText lines={2} />
          )}
          <AiRefusal
            action="Asking questions"
            error={asking.kind === "failed" ? asking.error : null}
            ready={aiReady}
          >
            {asking.kind === "failed" && (
              <p className="hf-form-error" role="alert">
                <SettingsLinked text={errorText(asking.error)} />
              </p>
            )}
          </AiRefusal>
          {asked && (
            <Suspense fallback={<SkeletonText lines={3} />}>
              <InlineQuestion ontologyId={o} questionId={asked} />
            </Suspense>
          )}
        </>
      )}
      {where !== "founder" && (
        <span className="on-card-actions">
          <ButtonLink
            size="sm"
            variant={canAsk ? "secondary" : "primary"}
            to={withLoad(paths.ask(o), loadOf)}
          >
            Ask your own question
          </ButtonLink>
          {where !== "load" && (
            <ButtonLink size="sm" to={withLoad(paths.explore(o), loadOf)}>
              Open the Explorer
            </ButtonLink>
          )}
        </span>
      )}
    </section>
  );
}
