import "./goals.css";
import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Archive, Plus, Target } from "lucide-react";
import {
  Button,
  ConfirmDialog,
  Dialog,
  EmptyState,
  Panel,
  Segmented,
  Select,
  SkeletonText,
  Tag,
  formatRelative,
} from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { ontologyQueries } from "../ontology/queries";
import { useOntology } from "../ontology/scope";
import {
  archiveGoal,
  confirmVariant,
  createGoal,
  discoverFindings,
  dismissVariant,
  findingQueries,
  goalQueries,
  goalsKey,
  updateGoal,
} from "./api";
import { ConditionList } from "./hunt-build";
import { HuntAuthoring, Segments, WordsList } from "./hunt";
import {
  GOAL_LIMITS,
  canAuthorGoals,
  compileMetric,
  goalLimits,
  goalText,
  numberProps,
  prefills,
  targetWords,
  type MetricState,
} from "./goals-model";
import {
  lastHuntLines,
  nounOf,
  refineOffered,
  refusal,
  variantCurrent,
  variantTitle,
  variantWhy,
  type Refusal,
} from "./hunt-model";
import { huntSchemaOf, versionQuestions } from "./hunt-schema";
import type { Goal } from "./model";

// Goals: what an ontology's people want to understand (a Metric: one number
// to watch, with a target) or find (a Hunt: a standing search whose leads the
// Leads tab lists). Owners and admins write them; they are never made
// for anyone, only prefilled. The panel shows each goal with its limits (10
// active an ontology, 3 hunts a workspace), a hunt's criteria in words, its last
// hunt, Hunt now, the variants its hunter suggests (applied only on Confirm)
// and, after many dismissals, Refine criteria.

type Hunt = Extract<Goal, { kind: "hunt" }>;

/**
 * An ontology's goals, inside its scope: the full panel on the Decisions
 * page, or `compact` for the overview, which leaves out the criteria and
 * variants. `quiet` shows nothing until the goals have been read (a page
 * that offers them as a side note).
 */
export function GoalsPanel({
  compact,
  quiet,
}: {
  compact?: boolean;
  quiet?: boolean;
}) {
  const { id: ws, role, grantee } = useWorkspace(),
    { id: o } = useOntology();
  const goals = useQuery(goalQueries.list(ws, o));
  const author = canAuthorGoals(role, grantee);
  const [editing, setEditing] = useState<Goal | "new" | null>(null);
  const list = goals.data ?? [];
  if (quiet && !goals.data) return null;
  const limits = goalLimits(list);
  return (
    <section aria-label="Goals">
      <Panel
        title="Goals"
        subtitle="What you want to understand or find. Decisions and leads are looked for against them."
        actions={
          author ? (
            <Button
              size="sm"
              icon={Plus}
              disabled={!limits.canAdd}
              onClick={() => setEditing("new")}
            >
              New goal
            </Button>
          ) : undefined
        }
      >
        <div className="dg-panel">
          {goals.isPending ? (
            <SkeletonText lines={3} />
          ) : goals.isError ? (
            <p role="alert" className="hf-form-error">
              Couldn’t read the goals. {goals.error.message}
            </p>
          ) : list.length === 0 ? (
            <EmptyState
              icon={Target}
              title="No goals yet"
              text={
                author
                  ? "A goal can be a number to watch, or a search for what you missed. Start with a few words."
                  : "An owner or admin writes the goals this ontology is read against."
              }
            />
          ) : (
            list.map((g) => (
              <GoalCard
                key={g.id}
                goal={g}
                author={author}
                compact={!!compact}
                onEdit={() => setEditing(g)}
              />
            ))
          )}
          {author && (
            <p className="dg-limits">
              <span>
                {limits.active} of {GOAL_LIMITS.active} goals in use
              </span>
              <span>At most {GOAL_LIMITS.hunts} hunts in the workspace</span>
            </p>
          )}
        </div>
        {editing && (
          <GoalEditor
            goal={editing === "new" ? undefined : editing}
            onClose={() => setEditing(null)}
          />
        )}
      </Panel>
    </section>
  );
}

function GoalCard({
  goal: g,
  author,
  compact,
  onEdit,
}: {
  goal: Goal;
  author: boolean;
  compact: boolean;
  onEdit: () => void;
}) {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient(),
    { notify } = useWorkspace();
  const [confirmArchive, setConfirmArchive] = useState(false),
    [pending, setPending] = useState(false);
  const run = async (
    f: () => Promise<unknown>,
    said: string,
    action: "hunt_now" | "save" = "save",
  ) => {
    setPending(true);
    try {
      await f();
      await qc.invalidateQueries({ queryKey: [ws, "ontology", o] });
      notify(said);
    } catch (e) {
      notify(refusal(e, action).text, true);
    } finally {
      setPending(false);
    }
  };
  return (
    <article className="dg-goal" aria-label="Goal">
      <div className="dg-goal-head">
        <p className="dg-goal-text">{g.text}</p>
        <Tag>
          {g.kind === "hunt" ? "Hunt" : g.kind === "metric" ? "Metric" : "Goal"}
        </Tag>
      </div>
      {g.kind === "metric" && g.target && (
        <p className="dg-muted">{targetWords(g.target)}</p>
      )}
      {g.watching !== undefined && g.watching > 0 && (
        <p className="dg-muted">
          Watching {g.watching} {g.watching === 1 ? "hypothesis" : "hypotheses"}
        </p>
      )}
      {g.kind === "hunt" && (
        <HuntSummary goal={g} author={author} compact={compact} />
      )}
      {author && (
        <div className="dg-actions">
          {g.kind === "hunt" && (
            <Button
              size="sm"
              pending={pending}
              onClick={() =>
                void run(
                  async () => {
                    const due = await discoverFindings(ws, o, g.id);
                    notify(
                      due ? `Hunting ${formatRelative(due)}` : "Hunting now",
                    );
                  },
                  "Hunt requested",
                  "hunt_now",
                )
              }
            >
              Hunt now
            </Button>
          )}
          <Button size="sm" onClick={onEdit}>
            Edit
          </Button>
          <Button
            size="sm"
            variant="ghost"
            icon={Archive}
            onClick={() => setConfirmArchive(true)}
          >
            Archive
          </Button>
        </div>
      )}
      {confirmArchive && (
        <ConfirmDialog
          title="Archive this goal?"
          description="Its leads and findings are retired at the next run. You can’t restore it, but you can write it again."
          confirmLabel="Archive"
          tone="danger"
          pending={pending}
          onConfirm={() =>
            run(() => archiveGoal(ws, o, g.id), "Goal archived").then(() =>
              setConfirmArchive(false),
            )
          }
          onCancel={() => setConfirmArchive(false)}
        />
      )}
    </article>
  );
}

function HuntSummary({
  goal: g,
  author,
  compact,
}: {
  goal: Hunt;
  author: boolean;
  compact: boolean;
}) {
  const { id: ws, notify } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient();
  const [busy, setBusy] = useState("");
  const last = lastHuntLines(g.last, ["subject", "subjects"]);
  // Dismissed leads of this hunt: enough of them, mostly "not a fit", offer
  // to refine the criteria.
  const dismissed = useQuery({
    ...findingQueries.list(ws, o, {
      goalId: g.id,
      kind: "lead",
      status: ["dismissed"],
    }),
    enabled: author && !compact,
  });
  const reasons = (dismissed.data?.findings ?? []).flatMap((f) =>
    f.base.status.kind === "dismissed" && f.base.status.reason
      ? [f.base.status.reason]
      : [],
  );
  const [refining, setRefining] = useState(false);
  const decide = async (
    key: string,
    f: () => Promise<unknown>,
    said: string,
  ) => {
    setBusy(key);
    try {
      await f();
      await qc.invalidateQueries({ queryKey: goalsKey(ws, o) });
      notify(said);
    } catch (e) {
      notify(refusal(e, "save").text, true);
      await qc.invalidateQueries({ queryKey: goalsKey(ws, o) });
    } finally {
      setBusy("");
    }
  };
  return (
    <>
      {!compact && g.words.length > 0 && (
        <WordsList
          words={g.words}
          counts={new Map()}
          noun={nounOf("subject")}
        />
      )}
      {!compact && g.criteriaJson === undefined && (
        <p className="dg-muted">
          The criteria are not shown to you: you don’t see every source they
          read.
        </p>
      )}
      <p className="dg-muted">
        {last.join(" · ")}
        {g.nextHuntAt && ` · Next hunt ${formatRelative(g.nextHuntAt)}`}
      </p>
      <p>
        <Link
          className="dg-chip-link"
          to={paths.ontologyDecisions(o, { tab: "leads", goalId: g.id })}
        >
          Leads for this hunt
        </Link>
      </p>
      {author &&
        !compact &&
        g.variants.map((v) => (
          <div
            key={v.variant}
            className="dg-variant"
            role="group"
            aria-label="Suggested change"
          >
            <strong>{variantTitle(v, nounOf("subject"))}</strong>
            <span className="dg-muted">
              {variantWhy(v)}: <Segments segments={v.words} />
            </span>
            {v.samples.length > 0 && (
              <span className="dg-samples">
                e.g. {v.samples.map((s) => s.name || s.id).join(", ")}
              </span>
            )}
            <div className="dg-actions">
              <Button
                size="sm"
                variant="primary"
                pending={busy === v.variant}
                disabled={!variantCurrent(v, g)}
                onClick={() =>
                  void decide(
                    v.variant,
                    () => confirmVariant(ws, o, g.id, v.variant, g.rev),
                    "Criteria changed",
                  )
                }
              >
                Confirm
              </Button>
              <Button
                size="sm"
                disabled={busy === v.variant}
                onClick={() =>
                  void decide(
                    v.variant,
                    () => dismissVariant(ws, o, g.id, v.variant),
                    "Dismissed",
                  )
                }
              >
                Dismiss
              </Button>
              {!variantCurrent(v, g) && (
                <span className="dg-muted">
                  The criteria changed since this was suggested.
                </span>
              )}
            </div>
          </div>
        ))}
      {author && !compact && refineOffered(reasons) && (
        <div className="dg-actions">
          <Button size="sm" onClick={() => setRefining(true)}>
            Refine criteria
          </Button>
          <span className="dg-muted">
            Many leads were dismissed as not a fit.
          </span>
        </div>
      )}
      {refining && (
        <GoalEditor goal={g} build onClose={() => setRefining(false)} />
      )}
    </>
  );
}

/** A goal's text and, by kind, its metric or its hunt: made new or changed. */
function GoalEditor({
  goal,
  build,
  onClose,
}: {
  goal?: Goal;
  build?: boolean;
  onClose: () => void;
}) {
  const { id: ws, notify } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    qc = useQueryClient();
  const [kind, setKind] = useState<"metric" | "hunt">(
      goal && goal.kind !== "unmeasured" ? goal.kind : "hunt",
    ),
    [text, setText] = useState(goal?.text ?? ""),
    [pending, setPending] = useState(false),
    [failure, setFailure] = useState<Refusal>();
  const version = useQuery({
    ...ontologyQueries.version(ws, o, ontology.currentVersionId ?? ""),
    enabled: !!ontology.currentVersionId && !goal,
  });
  const generations = useQuery({
    ...ontologyQueries.generations(ws, o),
    enabled: !goal,
  });
  const starts = useMemo(
    () =>
      prefills({
        goal: generations.data?.generations?.[0]?.goal,
        questions: versionQuestions(version.data?.version).slice(0, 5),
      }),
    [generations.data, version.data],
  );
  const t = goalText(text);
  const save = async (
    kindBody: { metric: MetricBody } | { hunt: { criteriaJson: string } },
  ) => {
    if (!t.ok) return;
    setPending(true);
    setFailure(undefined);
    try {
      if (goal)
        await updateGoal(ws, o, goal.id, {
          text: t.text,
          ...kindBody,
          ...(goal.kind === "hunt" ? { expectedRev: goal.rev } : {}),
        });
      else await createGoal(ws, o, { text: t.text, ...kindBody });
      await qc.invalidateQueries({ queryKey: [ws, "ontology", o] });
      notify(goal ? "Goal saved" : "Goal added");
      onClose();
    } catch (e) {
      setFailure(refusal(e, "save"));
    } finally {
      setPending(false);
    }
  };
  return (
    <Dialog title={goal ? "Edit goal" : "New goal"} onClose={onClose} size="xl">
      <div className="dg-editor">
        {!goal && (
          <Segmented
            label="Kind of goal"
            value={kind}
            onChange={(k) => setKind(k as "metric" | "hunt")}
            options={[
              { value: "metric", label: "Metric" },
              { value: "hunt", label: "Hunt" },
            ]}
          />
        )}
        <label className="hf-field">
          <span>
            {kind === "hunt"
              ? "What are you looking for?"
              : "What do you want to watch?"}
          </span>
          <textarea
            rows={3}
            data-autofocus
            value={text}
            maxLength={GOAL_LIMITS.text}
            placeholder={
              kind === "hunt"
                ? "Companies we passed on that went on to raise"
                : "Open deals worth over $50,000"
            }
            onChange={(e) => setText(e.target.value)}
          />
          <small>
            {t.ok ? `${text.trim().length} of ${GOAL_LIMITS.text}` : t.error}
          </small>
        </label>
        {!goal && starts.length > 0 && (
          <div className="dg-prefills" aria-label="Start from">
            {starts.map((p) => (
              <Button
                key={p.text}
                size="sm"
                variant="ghost"
                title={p.label}
                onClick={() => setText(p.text)}
              >
                {p.text}
              </Button>
            ))}
          </div>
        )}
        {kind === "hunt" ? (
          <HuntAuthoring
            text={text}
            existingJson={goal?.kind === "hunt" ? goal.criteriaJson : undefined}
            build={build}
            confirming={pending}
            confirmError={failure}
            onConfirm={(criteriaJson) => void save({ hunt: { criteriaJson } })}
          />
        ) : (
          <MetricEditor
            goal={goal?.kind === "metric" ? goal : undefined}
            pending={pending}
            failure={failure}
            ready={t.ok}
            onSave={(m) => void save({ metric: m })}
          />
        )}
        {failure && failure.kind !== "check" && (
          <p role="alert" className="hf-form-error">
            {failure.text}
          </p>
        )}
      </div>
    </Dialog>
  );
}

type MetricBody = import("./goals-model").MetricBody;

const FNS = [
  { value: "count", label: "How many" },
  { value: "sum", label: "Total of" },
  { value: "avg", label: "Average of" },
  { value: "min", label: "Smallest" },
  { value: "max", label: "Largest" },
];
const DIRECTIONS = [
  { value: "increase", label: "Increase to" },
  { value: "decrease", label: "Decrease to" },
  { value: "hold", label: "Hold at" },
];

/** A metric: a count or an aggregate over one type, and where it should be. */
function MetricEditor({
  goal,
  pending,
  failure,
  ready,
  onSave,
}: {
  goal?: Extract<Goal, { kind: "metric" }>;
  pending: boolean;
  failure?: Refusal;
  ready: boolean;
  onSave: (m: MetricBody) => void;
}) {
  const { id: ws } = useWorkspace(),
    { id: o, ontology } = useOntology();
  const version = useQuery({
    ...ontologyQueries.version(ws, o, ontology.currentVersionId ?? ""),
    enabled: !!ontology.currentVersionId && !goal,
  });
  const schema = useMemo(
    () => huntSchemaOf(version.data?.version),
    [version.data],
  );
  const types = [...schema.types.keys()];
  const [state, setState] = useState<MetricState>({
    subject: "",
    where: [],
    measure: { kind: "count" },
    target: goal?.target
      ? {
          value: goal.target.value,
          direction: goal.target.direction,
          by: goal.target.by ?? "",
        }
      : null,
  });
  const subject = state.subject || types[0] || "";
  const nums = numberProps(schema.types.get(subject)?.props ?? new Map());
  const full = { ...state, subject };
  // A saved metric's query stays: its target changes, and its words say what it is.
  const compiled = goal ? undefined : compileMetric(full);
  const target = state.target;
  const targetOk =
    !target || compileMetric({ ...full, subject: subject || "x", target }).ok;
  const body = goal
    ? {
        queryJson: goal.query,
        pointer: goal.pointer,
        ...(target
          ? {
              target: {
                value: target.value,
                direction:
                  `FOUNDRY_GOAL_DIRECTION_${target.direction.toUpperCase() as Uppercase<typeof target.direction>}` as const,
                ...(target.by ? { by: target.by } : {}),
              },
            }
          : {}),
      }
    : compiled?.ok
      ? compiled.value
      : undefined;
  return (
    <div className="dg-builder">
      {!goal && (
        <>
          <div className="dg-cond">
            <Select
              label="Measure"
              value={
                state.measure.kind === "count" ? "count" : state.measure.fn
              }
              options={FNS}
              onChange={(f) =>
                setState({
                  ...state,
                  measure:
                    f === "count"
                      ? { kind: "count" }
                      : {
                          kind: "aggregate",
                          fn: f as "sum",
                          prop: nums[0] ?? "",
                        },
                })
              }
            />
            {state.measure.kind === "aggregate" && (
              <Select
                label="Property"
                value={state.measure.prop}
                options={nums.map((p) => ({ value: p, label: p }))}
                placeholder="Choose a number…"
                onChange={(p) =>
                  setState({
                    ...state,
                    measure: {
                      ...(state.measure as { kind: "aggregate"; fn: "sum" }),
                      prop: p,
                    },
                  })
                }
              />
            )}
            <span>of</span>
            <Select
              label="Type"
              value={subject}
              options={types.map((t) => ({ value: t, label: t }))}
              onChange={(t) =>
                setState({
                  ...state,
                  subject: t,
                  where: [],
                  measure: { kind: "count" },
                })
              }
            />
          </div>
          <ConditionList
            schema={schema}
            typeName={subject}
            where={state.where}
            onAdd={(c) => setState({ ...state, where: [...state.where, c] })}
            onRemove={(i) =>
              setState({
                ...state,
                where: state.where.filter((_, j) => j !== i),
              })
            }
          />
        </>
      )}
      {goal && (
        <p className="dg-muted">
          Its measure can’t be changed: archive it and write a new one. You can
          change the target.
        </p>
      )}
      <label className="checkbox">
        <input
          type="checkbox"
          checked={!!target}
          onChange={(e) =>
            setState({
              ...state,
              target: e.target.checked
                ? { value: "", direction: "increase", by: "" }
                : null,
            })
          }
        />
        Set a target
      </label>
      {target && (
        <div className="dg-cond">
          <Select
            label="Direction"
            value={target.direction}
            options={DIRECTIONS}
            onChange={(d) =>
              setState({
                ...state,
                target: { ...target, direction: d as typeof target.direction },
              })
            }
          />
          <input
            aria-label="Target value"
            inputMode="decimal"
            value={target.value}
            onChange={(e) =>
              setState({
                ...state,
                target: { ...target, value: e.target.value },
              })
            }
          />
          <label>
            by{" "}
            <input
              aria-label="Target date"
              placeholder="2026-12-31"
              value={target.by}
              onChange={(e) =>
                setState({
                  ...state,
                  target: { ...target, by: e.target.value },
                })
              }
            />
          </label>
        </div>
      )}
      {compiled && !compiled.ok && <p className="dg-muted">{compiled.error}</p>}
      {failure?.kind === "check" && (
        <p role="alert" className="hf-form-error">
          {failure.text}
        </p>
      )}
      <div className="dg-actions">
        <Button
          variant="primary"
          pending={pending}
          disabled={!ready || !body || !targetOk}
          onClick={() => body && onSave(body)}
        >
          {goal ? "Save goal" : "Add goal"}
        </Button>
      </div>
    </div>
  );
}
