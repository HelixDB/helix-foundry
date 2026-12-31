import "./split.css";
import { useMemo, useState, type ReactNode } from "react";
import { useNavigate } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { ListPlus, TriangleAlert } from "lucide-react";
import type { OntologyVersion, PlanSourceRef } from "../../../shared/wfe";
import { ApiError, errorText } from "../../api";
import { Button, Dialog, Panel, Select, formatNumber } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { SettingsLinked } from "../workspace/ai-gate";
import { MAX_GOAL, readAgentBundle } from "./model";
import { Callout } from "./parts";
import {
  REDRAFT_DECISIONS,
  REDRAFT_LIMIT,
  redraftReads,
  redraftedAfter,
  subgraphFormProblems,
  subgraphPlanDraft,
  type SubgraphForm,
} from "./plan-forms";
import {
  planBaseOf,
  planReason,
  sourceKey,
  subgraphHue,
  type PlanField,
} from "./plan-model";
import {
  PlanSourceGrid,
  PlanSourcesPending,
  usePlanSourceOptions,
} from "./plan-sources";
import { createOntologyPlan } from "./queries";
import * as subgraphs from "./subgraphs";

// Add a subgraph or Redraft a subgraph (Generate's modes over a split newest
// version, and the Subgraphs tab's Redraft): a person's plan of one entry
// over the newest finished version, made proposed, which opens the plan page to
// confirm and run. Add names a new subgraph, says what it holds and which
// of the version's subgraphs it uses; Redraft picks one of them (its
// description and uses stay as the version has them) and may redraft those
// using it after it. Either has a goal (what to draft, or change; it starts
// as the goal of the generation that drafted the version) and its sources,
// ticked in the plan page's source grid (a redraft starts on the sources
// the version's subgraph reads). The form checks what the WFE checks
// (subgraphFormProblems) and shows each problem beside its field once Create
// was pressed or the field was filled in; plan-wide ones show throughout. A
// plan already proposed is replaced, which `replacing` says first.

/** What starts the form: the newest finished version (read alone) and its generation's goal. */
export type SubgraphPlanProps = {
  kind: SubgraphForm["kind"];
  version: OntologyVersion;
  startingGoal: string;
  // The subgraph a redraft starts on; the version's first otherwise.
  subgraph?: string;
  keepSample: boolean;
  // When the plan this one replaces was proposed, if one is.
  replacing?: string | null;
  // Why nothing can be created now (a plan running, no AI provider), shown
  // in place of the error and disabling Create.
  blocked?: ReactNode;
  onCancel?: () => void;
};

// The checks' words start with a subgraph's name as often as not, whose
// case is its own: they get a closing stop, never a capital.
const stopped = (message: string) =>
  /[.!?]$/.test(message) ? message : message + ".";

export function SubgraphPlanForm({
  kind,
  version,
  startingGoal,
  subgraph,
  keepSample,
  replacing,
  blocked,
  onCancel,
}: SubgraphPlanProps) {
  const { id } = useWorkspace(),
    o = version.ontologyId || "",
    navigate = useNavigate(),
    qc = useQueryClient();
  const layout = useMemo(
      () => readAgentBundle(version.definition).layout,
      [version],
    ),
    base = useMemo(
      () => planBaseOf(layout, version.subgraphs),
      [layout, version.subgraphs],
    ),
    names = base.map((s) => s.name);
  const options = usePlanSourceOptions(keepSample);
  // Add's fields.
  const [name, setName] = useState(""),
    [description, setDescription] = useState(""),
    [uses, setUses] = useState<string[]>([]);
  // Redraft's subgraph, and whether those using it follow.
  const [picked, setPicked] = useState(
      () => (subgraph && names.includes(subgraph) ? subgraph : names[0]) || "",
    ),
    [dependents, setDependents] = useState(false);
  const [goal, setGoal] = useState(startingGoal);
  // The sources: a redraft's start as its subgraph reads them.
  const sourcesOf = (name: string): PlanSourceRef[] => [
    ...(base.find((s) => s.name === name)?.sources ?? []),
  ];
  const [sources, setSources] = useState<PlanSourceRef[]>(() =>
    kind === "redraft" ? sourcesOf(picked) : [],
  );
  const [attempted, setAttempted] = useState(false),
    [pending, setPending] = useState(false),
    [error, setError] = useState<unknown>(null);

  const form: SubgraphForm =
    kind === "add"
      ? { kind, name, description, uses, goal, sources }
      : {
          kind,
          subgraph: picked,
          includeDependents: dependents,
          goal,
          sources,
        };
  const problems = subgraphFormProblems(form, base),
    // A field's problem shows once it was filled in, or Create pressed.
    filled: Record<PlanField, boolean> = {
      plan: true,
      name: !!name.trim(),
      description: !!description.trim(),
      uses: true,
      sources: sources.length > 0,
    },
    about = (field: PlanField) =>
      problems
        .filter(
          (p) =>
            p.field === field &&
            p.entry !== null &&
            (attempted || filled[field]),
        )
        .map((p) => p.message),
    planWide = problems.filter((p) => p.entry === null).map((p) => p.message);
  const goalChars = [...goal.trim()].length;
  const title = kind === "add" ? name.trim() || "the new subgraph" : picked;
  const after =
    kind === "redraft" && dependents ? redraftedAfter(picked, base) : [];

  const submit = async () => {
    setAttempted(true);
    if (problems.length || goalChars > MAX_GOAL || blocked) return;
    setPending(true);
    setError(null);
    try {
      const { plan } = await createOntologyPlan(id, o, {
        plan: subgraphPlanDraft(form, base),
      });
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      if (plan) navigate(paths.plan(o, plan.id));
    } catch (e) {
      setError(e);
    } finally {
      setPending(false);
    }
  };

  const fieldError = (messages: string[]) =>
    messages.length > 0 && (
      <small className="on-error-text">{messages.map(stopped).join(" ")}</small>
    );

  return (
    <div className="on-stack">
      {kind === "add" ? (
        <Panel title="The new subgraph">
          <div className="on-plan-fields">
            <label className="hf-field">
              <span>Name</span>
              <input
                value={name}
                placeholder="e.g. fulfilment"
                maxLength={64}
                aria-invalid={about("name").length > 0 || undefined}
                onChange={(e) => setName(e.target.value)}
              />
              {fieldError(about("name")) || (
                <small>
                  Lower-case letters, digits or _, starting with a letter.
                </small>
              )}
            </label>
            <label className="hf-field">
              <span>Description</span>
              <input
                value={description}
                placeholder="What it holds, in a sentence or two"
                aria-invalid={about("description").length > 0 || undefined}
                onChange={(e) => setDescription(e.target.value)}
              />
              {fieldError(about("description")) || (
                <small>
                  {new TextEncoder().encode(description.trim()).length} of{" "}
                  {subgraphs.MAX_DESCRIPTION_BYTES} bytes
                </small>
              )}
            </label>
          </div>
          {names.length > 0 && (
            <div
              className="on-split-uses"
              role="group"
              aria-label={`${title} uses`}
            >
              <span>Uses</span>
              {names.map((n) => (
                <label key={n} className="checkbox">
                  <input
                    type="checkbox"
                    checked={uses.includes(n)}
                    onChange={(e) =>
                      setUses((u) =>
                        e.target.checked
                          ? names.filter((x) => x === n || u.includes(x))
                          : u.filter((x) => x !== n),
                      )
                    }
                  />
                  {n}
                </label>
              ))}
            </div>
          )}
          {fieldError(about("uses"))}
        </Panel>
      ) : (
        <Panel title="The subgraph to redraft">
          <div className="on-plan-fields">
            <div className="hf-field">
              <span aria-hidden>Subgraph</span>
              <Select
                label="Subgraph to redraft"
                value={picked}
                onChange={(to) => {
                  setPicked(to);
                  setSources(sourcesOf(to));
                }}
                options={names.map((n) => ({ value: n, label: n }))}
              />
            </div>
            <label className="checkbox">
              <input
                type="checkbox"
                checked={dependents}
                onChange={(e) => setDependents(e.target.checked)}
              />
              Then redraft the subgraphs that use it
            </label>
          </div>
          {fieldError(about("name"))}
          {fieldError(about("description"))}
          {fieldError(about("uses"))}
          <p className="on-muted">
            {redraftReads(layout, picked)} {REDRAFT_LIMIT}
            {after.length > 0 &&
              ` After ${picked}, the plan redrafts ${after.join(", then ")}, so they can use what it adds.`}
          </p>
          <p className="on-muted">{REDRAFT_DECISIONS}</p>
        </Panel>
      )}
      <Panel title={kind === "add" ? "What to draft" : "What to change"}>
        <label className="hf-field on-goal">
          <span className="hf-sr-only">
            {kind === "add" ? "What to draft" : "What to change"}
          </span>
          <textarea
            rows={3}
            value={goal}
            placeholder={
              kind === "add"
                ? "e.g. Which shipments are late, per customer address"
                : "e.g. Track each order's refunds as well"
            }
            onChange={(e) => setGoal(e.target.value)}
          />
          <small className={goalChars > MAX_GOAL ? "on-error-text" : undefined}>
            {goalChars > MAX_GOAL
              ? `${formatNumber(goalChars - MAX_GOAL)} characters too long.`
              : `Optional. ${formatNumber(MAX_GOAL - goalChars)} characters left.`}
          </small>
        </label>
      </Panel>
      <Panel
        title="Its sources"
        subtitle={`What ${title} drafts from. A source may sit in several subgraphs.`}
        padded={false}
      >
        {options.state === "ready" ? (
          <PlanSourceGrid
            label={`Sources of ${title}`}
            options={options.options}
            columns={[
              {
                name: title,
                label: title,
                chosen: sources,
                hue: subgraphHue(
                  kind === "add" ? [...names, name.trim()] : names,
                  kind === "add" ? name.trim() : picked,
                ),
              },
            ]}
            onToggle={(_, source, on) =>
              setSources((all) =>
                on
                  ? [...all, source.ref]
                  : all.filter((r) => sourceKey(r) !== source.key),
              )
            }
          />
        ) : (
          <PlanSourcesPending sources={options} />
        )}
        {fieldError(about("sources"))}
      </Panel>
      <div className="on-generate-foot">
        {planWide.length > 0 && (
          <p className="on-muted" role="status">
            {planWide.map(stopped).join(" ")}
          </p>
        )}
        {replacing && (
          <p className="on-muted">
            This replaces the proposed plan from {replacing}.
          </p>
        )}
        {blocked}
        {!!error && (
          <Callout
            icon={TriangleAlert}
            tone="danger"
            title="Couldn’t make the plan"
            text={
              planReason(error) === "FOUNDRY_SUBGRAPH_PLAN_LIVE" ? (
                "A subgraph plan is running on this ontology: pause or cancel it first."
              ) : (
                <SettingsLinked
                  text={
                    // A plan the checks refuse, in their words.
                    error instanceof ApiError && error.code === 3
                      ? stopped(error.message)
                      : errorText(error)
                  }
                />
              )
            }
          />
        )}
        <div className="hf-form-actions">
          {onCancel && <Button onClick={onCancel}>Cancel</Button>}
          <Button
            variant="primary"
            icon={ListPlus}
            pending={pending}
            disabled={!!blocked || goalChars > MAX_GOAL}
            onClick={() => void submit()}
          >
            {kind === "add" ? "Plan this subgraph" : "Plan the redraft"}
          </Button>
        </div>
      </div>
    </div>
  );
}

/**
 * The form in a dialog, for pages that aren't Generate (the Subgraphs tab's
 * Redraft): it leaves for the plan page once the plan is made.
 */
export function SubgraphPlanDialog(
  props: Omit<SubgraphPlanProps, "onCancel"> & { onClose: () => void },
) {
  const { onClose, ...form } = props;
  return (
    <Dialog
      title={props.kind === "add" ? "Add a subgraph" : "Redraft a subgraph"}
      size="xl"
      onClose={onClose}
    >
      <SubgraphPlanForm {...form} onCancel={onClose} />
    </Dialog>
  );
}
