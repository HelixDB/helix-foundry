import "./goals.css";
import { useState } from "react";
import { Plus, X } from "lucide-react";
import { Button, Segmented, Select } from "../../kit";
import {
  CRITERIA_LIMITS,
  type AnchorKind,
  type Condition,
} from "./hunt-criteria";
import {
  criterionAt,
  dateColumns,
  opsFor,
  reduceBuilder,
  stepOptions,
  typedValue,
  type BQuery,
  type BuilderAction,
  type BuilderState,
  type CriterionRef,
  type HuntSchema,
  type PropKind,
  type QueryRef,
} from "./hunt-builder";
import { countLine, nounOf } from "./hunt-model";
import type { CriterionCount } from "./model";

// The criteria builder, on every build and the only way to write criteria
// without an AI: Match criteria, then per alternative an anchor ("Passed on"
// or "Known since", with its date column), absences and a success, each a
// type path with conditions and a live count (./hunt.tsx dry-runs what
// the state compiles to). Every control is an action on the state
// (./hunt-builder.ts), which refuses what the criteria's bounds don't allow;
// the backend's Check has the last word, shown by ./hunt.tsx.

const OP_WORDS: Record<string, string> = {
  "=": "is",
  "!=": "is not",
  "<": "is below",
  "<=": "is at most",
  ">": "is above",
  ">=": "is at least",
  contains: "contains",
  starts_with: "starts with",
  is_null: "is empty",
  not_null: "is set",
};
const KIND_HINT = {
  date: "2025-01-31 or today-180d",
  datetime: "2025-01-31 or today-180d",
  number: "a number",
  bool: "true or false",
  text: "text",
} as const;

export function HuntBuilder({
  schema,
  state,
  onChange,
  counts,
}: {
  schema: HuntSchema;
  state: BuilderState;
  onChange: (s: BuilderState) => void;
  counts: ReadonlyMap<string, CriterionCount>;
}) {
  const noun = nounOf(state.subject);
  const act = (a: BuilderAction) => onChange(reduceBuilder(schema, state, a));
  const type = schema.types.get(state.subject);
  const view = (
    ref: CriterionRef,
    title: string,
    dated: boolean,
    removable: boolean,
  ) => (
    <CriterionView
      key={`${ref.role}:${"alt" in ref ? ref.alt : ""}:${"index" in ref ? ref.index : ""}`}
      schema={schema}
      state={state}
      cref={ref}
      title={title}
      dated={dated}
      removable={removable}
      counts={counts}
      noun={noun}
      act={act}
    />
  );
  return (
    <div className="dg-builder">
      <div className="dg-cond">
        <label>
          Looking for{" "}
          <Select
            label="Looking for"
            value={state.subject}
            options={[...schema.types.keys()].map((t) => ({
              value: t,
              label: t,
            }))}
            onChange={(t) => act({ do: "subject", type: t })}
          />
        </label>
        <label>
          Known by{" "}
          <Select
            label="Known by"
            value={state.identity ?? ""}
            options={[
              { value: "", label: "Its record" },
              ...(type?.identifiers ?? []).map((i) => ({ value: i, label: i })),
            ]}
            onChange={(i) => act({ do: "identity", prop: i || null })}
          />
        </label>
      </div>
      <section aria-label="Match criteria" className="dg-alt">
        <h4>Match criteria</h4>
        <p className="dg-muted">
          Why a {noun[0]} fits. All of these must hold.
        </p>
        {state.match.map((_, index) =>
          view(
            { role: "match", index },
            `Match ${index + 1}`,
            false,
            state.match.length > 1,
          ),
        )}
        <Button
          size="sm"
          icon={Plus}
          disabled={state.match.length >= CRITERIA_LIMITS.match}
          onClick={() => act({ do: "add_match" })}
        >
          Add a match
        </Button>
      </section>
      {state.alternatives.map((alt, i) => (
        <section
          key={alt.name}
          aria-label={`Alternative ${i + 1}`}
          className="dg-alt"
        >
          <div className="dg-crit-head">
            <h4>Alternative {i + 1}: how it was missed</h4>
            {state.alternatives.length > 1 && (
              <Button
                size="sm"
                variant="ghost"
                icon={X}
                aria-label={`Remove alternative ${i + 1}`}
                onClick={() => act({ do: "remove_alternative", alt: i })}
              />
            )}
          </div>
          <Segmented
            label={`Alternative ${i + 1} anchor`}
            value={alt.kind}
            onChange={(k) =>
              act({ do: "anchor_kind", alt: i, kind: k as AnchorKind })
            }
            options={[
              { value: "decided", label: "Passed on" },
              { value: "known", label: "Known since" },
            ]}
          />
          {view(
            { role: "anchor", alt: i },
            alt.kind === "decided" ? "Passed on" : "Known since",
            true,
            false,
          )}
          {alt.absent.map((_, index) =>
            view(
              { role: "absent", alt: i, index },
              `Never ${index + 1}`,
              false,
              true,
            ),
          )}
          <div className="dg-actions">
            <Button
              size="sm"
              icon={Plus}
              disabled={alt.absent.length >= CRITERIA_LIMITS.absent}
              onClick={() => act({ do: "add_absent", alt: i })}
            >
              Add an absence
            </Button>
          </div>
          {alt.success ? (
            view({ role: "success", alt: i }, "What happened after", true, true)
          ) : (
            <Button
              size="sm"
              icon={Plus}
              onClick={() => act({ do: "add_success", alt: i })}
            >
              Add what happened after
            </Button>
          )}
        </section>
      ))}
      <Button
        icon={Plus}
        disabled={state.alternatives.length >= CRITERIA_LIMITS.alternatives}
        onClick={() => act({ do: "add_alternative" })}
      >
        Add an alternative
      </Button>
    </div>
  );
}

function CriterionView({
  schema,
  state,
  cref,
  title,
  dated,
  removable,
  counts,
  noun,
  act,
}: {
  schema: HuntSchema;
  state: BuilderState;
  cref: CriterionRef;
  title: string;
  dated: boolean;
  removable: boolean;
  counts: ReadonlyMap<string, CriterionCount>;
  noun: readonly [string, string];
  act: (a: BuilderAction) => void;
}) {
  const crit = criterionAt(state, cref)!;
  const count = counts.get(crit.name);
  return (
    <div className="dg-crit" role="group" aria-label={title}>
      <div className="dg-crit-head">
        <span>{title}</span>
        <span className="dg-count">
          {countLine(count, noun as ReturnType<typeof nounOf>)}
        </span>
        {removable && (
          <Button
            size="sm"
            variant="ghost"
            icon={X}
            aria-label={`Remove ${title}`}
            onClick={() => act({ do: "remove", ref: cref })}
          />
        )}
      </div>
      {crit.any.map((q, branch) => (
        <div key={branch} className="dg-branch">
          {branch > 0 && <span className="dg-muted">or</span>}
          <BranchView
            schema={schema}
            state={state}
            qref={{ ...cref, branch }}
            q={q}
            dated={dated}
            act={act}
            canRemove={crit.any.length > 1}
          />
        </div>
      ))}
      <div className="dg-actions">
        <Button
          size="sm"
          variant="ghost"
          icon={Plus}
          disabled={crit.any.length >= CRITERIA_LIMITS.any}
          onClick={() => act({ do: "add_branch", ref: cref })}
        >
          Or another way
        </Button>
      </div>
    </div>
  );
}

function BranchView({
  schema,
  state,
  qref,
  q,
  dated,
  act,
  canRemove,
}: {
  schema: HuntSchema;
  state: BuilderState;
  qref: QueryRef;
  q: BQuery;
  dated: boolean;
  act: (a: BuilderAction) => void;
  canRemove: boolean;
}) {
  const steps = stepOptions(schema, state.subject, q.steps);
  const kind = dated
    ? qref.role === "anchor"
      ? state.alternatives[qref.alt]!.kind
      : "success"
    : null;
  const dates = kind ? dateColumns(schema, state.subject, q, kind) : [];
  const types = [state.subject, ...q.steps.map((s) => s.to)];
  return (
    <>
      <div className="dg-path">
        {types.map((t, i) => (
          <span key={i}>
            {i > 0 && (
              <span className="dg-muted">
                {" "}
                {q.steps[i - 1]!.dir === "in" ? "← " : "→ "}
                {q.steps[i - 1]!.via}{" "}
              </span>
            )}
            <strong>{t}</strong>
          </span>
        ))}
        {steps.length > 0 && q.steps.length < CRITERIA_LIMITS.steps && (
          <Select
            label="Follow a link"
            value=""
            placeholder="Follow a link…"
            options={steps.map((s, i) => ({
              value: String(i),
              label: `${s.dir === "in" ? "←" : "→"} ${s.via} ${s.to}`,
            }))}
            onChange={(i) => {
              const s = steps[Number(i)]!;
              act({
                do: "add_step",
                ref: qref,
                via: s.via,
                dir: s.dir,
                to: s.to,
              });
            }}
          />
        )}
        {q.steps.length > 0 && (
          <Button
            size="sm"
            variant="ghost"
            onClick={() => act({ do: "remove_step", ref: qref })}
          >
            Remove last link
          </Button>
        )}
        {canRemove && (
          <Button
            size="sm"
            variant="ghost"
            onClick={() => act({ do: "remove_branch", ref: qref })}
          >
            Remove this way
          </Button>
        )}
      </div>
      {types.map((t, i) => (
        <ConditionList
          key={i}
          schema={schema}
          typeName={t}
          where={i === 0 ? q.where : q.steps[i - 1]!.where}
          onAdd={(condition) =>
            act({
              do: "add_condition",
              ref: { ...qref, step: i - 1, cond: 0 },
              condition,
            })
          }
          onRemove={(cond) =>
            act({ do: "remove_condition", ref: { ...qref, step: i - 1, cond } })
          }
        />
      ))}
      {kind && (
        <label className="dg-cond">
          <span>
            {kind === "decided"
              ? "Passed on"
              : kind === "known"
                ? "Known since"
                : "Dated"}{" "}
            (date column)
          </span>
          <Select
            label="Date column"
            value={q.date ? `${q.date.at}:${q.date.prop}` : ""}
            placeholder={dates.length ? "Choose…" : "No date on this path"}
            options={dates.map((d) => ({
              value: `${d.at}:${d.prop}`,
              label: `${types[d.at]}.${d.prop}`,
            }))}
            onChange={(v) => {
              const [at, ...prop] = v.split(":");
              act({
                do: "date",
                ref: qref,
                col: { at: Number(at), prop: prop.join(":") },
              });
            }}
          />
        </label>
      )}
    </>
  );
}

/**
 * A type's conditions, with a row to add one: a property, a test and a value
 * of the property's kind. Existing ones read in words and are removed, not
 * edited.
 */
export function ConditionList({
  schema,
  typeName,
  where,
  onAdd,
  onRemove,
}: {
  schema: HuntSchema;
  typeName: string;
  where: readonly Condition[];
  onAdd: (c: Condition) => void;
  onRemove: (index: number) => void;
}) {
  const props: ReadonlyMap<string, PropKind> =
    schema.types.get(typeName)?.props ?? new Map();
  const names = [...props.keys()];
  const [prop, setProp] = useState(""),
    [op, setOp] = useState("="),
    [text, setText] = useState("");
  const kind = props.get(prop);
  const nullOp = op === "is_null" || op === "not_null";
  const value = nullOp ? undefined : typedValue(kind, text);
  const ready = !!prop && (nullOp || value !== undefined);
  return (
    <div className="dg-values" aria-label={`${typeName} conditions`}>
      {where.map((c, i) => (
        <div key={i} className="dg-cond">
          <span>
            {typeName}.{c.prop} {OP_WORDS[c.op]}
            {"value" in c && (
              <>
                {" "}
                <span className="dg-chip">{String(c.value)}</span>
              </>
            )}
          </span>
          <Button
            size="sm"
            variant="ghost"
            icon={X}
            aria-label={`Remove condition on ${c.prop}`}
            onClick={() => onRemove(i)}
          />
        </div>
      ))}
      {names.length > 0 && (
        <div className="dg-cond">
          <Select
            label={`${typeName} property`}
            value={prop}
            placeholder={`${typeName} where…`}
            options={names.map((n) => ({ value: n, label: n }))}
            onChange={(p) => {
              setProp(p);
              setOp("=");
              setText("");
            }}
          />
          {prop && (
            <Select
              label="Test"
              value={op}
              options={opsFor(kind).map((o) => ({
                value: o,
                label: OP_WORDS[o]!,
              }))}
              onChange={setOp}
            />
          )}
          {prop && !nullOp && (
            <input
              aria-label={`${prop} value`}
              placeholder={KIND_HINT[kind ?? "text"]}
              value={text}
              onChange={(e) => setText(e.target.value)}
            />
          )}
          <Button
            size="sm"
            disabled={!ready}
            onClick={() => {
              onAdd((nullOp ? { prop, op } : { prop, op, value }) as Condition);
              setProp("");
              setText("");
              setOp("=");
            }}
          >
            Add condition
          </Button>
        </div>
      )}
    </div>
  );
}
