import "./goals.css";
import { useEffect, useMemo, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { Sparkles, X } from "lucide-react";
import { Link } from "react-router-dom";
import { Button, Segmented } from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { AiGate, useAiConfigured } from "../workspace/ai-gate";
import { ontologyQueries } from "../ontology/queries";
import { useOntology } from "../ontology/scope";
import { draftHunt, dryRunHunt, findingQueries } from "./api";
import { HuntBuilder } from "./hunt-build";
import {
  compile,
  fromCriteria,
  initialState,
  type BuilderState,
} from "./hunt-builder";
import {
  criteriaJson,
  dropCriterion,
  editValue,
  parseCriteria,
  valueSlots,
  type Criteria,
} from "./hunt-criteria";
import {
  CAVEAT_TEXT,
  confirmable,
  countLine,
  countsByName,
  dataCaveat,
  draftReview,
  nounOf,
  refusal,
  type Refusal,
} from "./hunt-model";
import { huntSchemaOf } from "./hunt-schema";
import type { CriterionCount, HuntWords, Segment } from "./model";

// Hunt authoring: the owner's words become criteria one of two ways: a model
// drafts them (AI builds only: text → Draft → criteria in words with counts
// and named samples, of which only values may be edited, or a criterion
// deleted), or the person builds them (./hunt-build.tsx), the only way
// without an AI. Either way the same dry run counts each criterion, the
// backend's Check has its say in its own words, and nothing is saved until
// Confirm. Samples, subject names and goal text are the server's data and
// shown as text.

// FoundryHuntWords.role: the backend writes "absent" (the proto's words say
// "absence").
const ROLE_LABEL: Record<string, string> = {
  match: "Match",
  anchor: "Anchor",
  absent: "Absent",
  absence: "Absent",
  success: "Success",
};

/** What a dry run is of: the criteria's JSON once it has stopped changing. */
function useDebounced<T>(value: T, ms: number): T {
  const [v, setV] = useState(value);
  useEffect(() => {
    const t = setTimeout(() => setV(value), ms);
    return () => clearTimeout(t);
  }, [value, ms]);
  return v;
}

type Shown = {
  words: HuntWords[];
  counts: CriterionCount[];
  warnings: string[];
};

export function HuntAuthoring({
  text,
  existingJson,
  build,
  confirming,
  confirmError,
  onConfirm,
}: {
  // The goal's text, which a draft is made from.
  text: string;
  // The hunt being changed, if any.
  existingJson?: string;
  // Opens in the builder (Refine criteria).
  build?: boolean;
  confirming: boolean;
  confirmError?: Refusal;
  onConfirm: (criteriaJson: string) => void;
}) {
  const { id: ws, role } = useWorkspace(),
    { id: o, ontology } = useOntology();
  const settings = useQuery({
    ...findingQueries.settings(ws),
    enabled: canManage(role),
  });
  const aiReady = useAiConfigured();
  const canDraft =
    !!settings.data?.agentEnabled &&
    !!settings.data?.agentAvailable &&
    aiReady !== false;
  const version = useQuery({
    ...ontologyQueries.version(ws, o, ontology.currentVersionId ?? ""),
    enabled: !!ontology.currentVersionId,
  });
  const schema = useMemo(
    () => huntSchemaOf(version.data?.version),
    [version.data],
  );

  const initial = existingJson ? parseCriteria(existingJson) : undefined;
  // Until a person chooses, the way it starts: the builder when asked for
  // (Refine criteria), the words a hunt has, a draft where drafting is on
  // (read with the settings, so the choice can't be made before they are).
  const [chosen, setMode] = useState<"describe" | "build" | null>(null);
  const mode =
    chosen ??
    (build ? "build" : existingJson || canDraft ? "describe" : "build");
  const [criteria, setCriteria] = useState<Criteria | null>(
    initial?.ok ? initial.value : null,
  );
  const [builder, setBuilder] = useState<BuilderState | null>(null);
  const [note, setNote] = useState("");
  const drafting = useMutation({ mutationFn: () => draftHunt(ws, o, text) });
  const review = drafting.data ? draftReview(drafting.data) : undefined;
  // The builder starts from the criteria it can take, else from its first type.
  const seedBuilder = () => {
    const taken = criteria ? fromCriteria(criteria) : undefined;
    if (taken?.ok) setBuilder(taken.value);
    else {
      setNote(
        taken
          ? `The builder can't take these criteria (${taken.error}) so it starts fresh.`
          : "",
      );
      const first = [...schema.types.keys()][0];
      setBuilder(first ? initialState(schema, first) : null);
    }
  };
  const startBuilder = () => {
    setMode("build");
    seedBuilder();
  };
  useEffect(() => {
    if (mode === "build" && !builder && schema.types.size) seedBuilder();
  }, [mode, builder, schema]);

  const built = mode === "build" && builder ? compile(builder) : undefined;
  const live = mode === "build" ? (built?.ok ? built.value : null) : criteria;
  const json = live ? criteriaJson(live) : null;
  const debounced = useDebounced(json, 600);
  const dry = useQuery({
    queryKey: [ws, "ontology", o, "hunt-dry-run", debounced],
    queryFn: () => dryRunHunt(ws, o, debounced!),
    enabled: !!debounced && debounced === json,
    retry: false,
    staleTime: 60_000,
  });
  // The draft's own counts stand for criteria still as it drafted them (its
  // text, read and written again); once a value changes, the dry run's do.
  const drafted =
    drafting.data?.kind === "draft" &&
    review?.kind === "draft" &&
    review.criteria.ok
      ? { data: drafting.data, json: criteriaJson(review.criteria.value) }
      : undefined;
  const shown: Shown | undefined =
    drafted && drafted.json === json ? drafted.data : dry.data;
  const refused = dry.error ? refusal(dry.error, "save") : confirmError;
  const subject = live?.subject ?? builder?.subject ?? "";
  const noun = nounOf(subject);
  const counts = countsByName(shown?.counts ?? []);
  const caveat = dataCaveat(
    live ?? undefined,
    shown?.counts ?? [],
    review?.kind === "cannot" ? review.why : undefined,
  );
  const ready =
    !!json &&
    !!shown &&
    !dry.isFetching &&
    debounced === json &&
    confirmable({ ok: true, value: live! }, refused, counts);
  const draftRefused = drafting.error
    ? refusal(drafting.error, "draft")
    : undefined;

  return (
    <div className="dg-editor">
      {canDraft && !existingJson && (
        <Segmented
          label="How to write the criteria"
          value={mode}
          onChange={(m) =>
            m === "build" ? startBuilder() : setMode("describe")
          }
          options={[
            { value: "describe", label: "Describe it" },
            { value: "build", label: "Build it" },
          ]}
        />
      )}
      {!canDraft && !existingJson && (
        <p className="dg-muted">
          Drafting from your words needs “Find decisions with AI”
          {canManage(role) && (
            <>
              {" "}
              (
              <Link to={paths.settings("decisions")}>Settings › Decisions</Link>
              )
            </>
          )}
          . Build the criteria here instead: it works with no AI.
        </p>
      )}
      {aiReady === false && !existingJson && (
        <AiGate action="Drafting a hunt" />
      )}

      {mode === "describe" && !criteria && (
        <div className="dg-actions">
          <Button
            variant="primary"
            icon={Sparkles}
            pending={drafting.isPending}
            disabled={!text.trim()}
            onClick={() => {
              setNote("");
              drafting.mutate(undefined, {
                onSuccess: (d) => {
                  const r = draftReview(d);
                  if (r.kind === "draft" && r.criteria.ok)
                    setCriteria(r.criteria.value);
                },
              });
            }}
          >
            Draft criteria
          </Button>
          <span className="dg-muted">
            Costs up to $0.10 of this month’s cap. You confirm what it drafts.
          </span>
        </div>
      )}
      {draftRefused && (
        <p role="alert" className="hf-form-error">
          {draftRefused.text}
        </p>
      )}
      {review?.kind === "cannot" && (
        <p role="status" className="dg-caveat">
          {review.text}
        </p>
      )}
      {review?.kind === "draft" && !review.criteria.ok && (
        <p role="alert" className="hf-form-error">
          The draft doesn’t read as criteria ({review.criteria.error}). Build
          them instead.
        </p>
      )}
      {mode === "describe" &&
        (review?.kind === "cannot" ||
          draftRefused ||
          (review?.kind === "draft" && !review.criteria.ok)) && (
          <Button onClick={startBuilder}>Build it myself</Button>
        )}

      {mode === "describe" && criteria && (
        <>
          <ValueEditor criteria={criteria} onChange={setCriteria} />
          <div className="dg-actions">
            <Button size="sm" onClick={startBuilder}>
              Change the structure in the builder
            </Button>
          </div>
        </>
      )}
      {mode === "build" &&
        (builder ? (
          <HuntBuilder
            schema={schema}
            state={builder}
            onChange={setBuilder}
            counts={counts}
          />
        ) : (
          <p className="dg-muted">
            {version.isPending && ontology.currentVersionId
              ? "Reading the ontology…"
              : "This ontology has no types to build from yet."}
          </p>
        ))}
      {note && <p className="dg-muted">{note}</p>}
      {mode === "build" && built && !built.ok && (
        <p className="dg-muted">{built.error}</p>
      )}

      {shown && (
        <section
          aria-label="What these criteria find"
          className="dg-words-section"
        >
          <h4>What these criteria find</h4>
          <WordsList
            words={shown.words}
            counts={counts}
            noun={noun}
            onDrop={
              mode === "describe" && criteria
                ? (name) =>
                    setCriteria((c) => (c && dropCriterion(c, name)) || c)
                : undefined
            }
            droppable={
              criteria ? (name) => !!dropCriterion(criteria, name) : () => false
            }
          />
          {shown.warnings.map((w) => (
            <p key={w} className="dg-warning" role="note">
              {w}
            </p>
          ))}
        </section>
      )}
      {dry.isFetching && (
        <p className="dg-muted" role="status">
          Counting…
        </p>
      )}
      {caveat && (
        <p className="dg-caveat" role="note">
          {CAVEAT_TEXT[caveat]}
        </p>
      )}
      {refused && refused.kind !== "other" && (
        <p role="alert" className="hf-form-error">
          {refused.text}
        </p>
      )}
      <div className="dg-actions">
        <Button
          variant="primary"
          pending={confirming}
          disabled={!ready}
          onClick={() => onConfirm(json!)}
        >
          Confirm criteria
        </Button>
        {!ready && json && (
          <span className="dg-muted">
            Every match needs at least one {noun[0]} before it can be confirmed.
          </span>
        )}
      </div>
    </div>
  );
}

/** A criterion's words, its count and its named samples, all text. */
export function WordsList({
  words,
  counts,
  noun,
  onDrop,
  droppable,
}: {
  words: HuntWords[];
  counts: ReadonlyMap<string, CriterionCount>;
  noun: ReturnType<typeof nounOf>;
  onDrop?: (name: string) => void;
  droppable?: (name: string) => boolean;
}) {
  return (
    <ul className="dg-words">
      {words.map((w) => {
        const c = counts.get(w.name);
        return (
          <li key={w.name}>
            <span className="dg-role">{ROLE_LABEL[w.role]}</span>
            <span>
              <Segments segments={w.segments} />{" "}
              <span className="dg-count">{countLine(c, noun)}</span>
              {onDrop && droppable?.(w.name) && (
                <Button
                  size="sm"
                  variant="ghost"
                  icon={X}
                  aria-label={`Delete ${w.name}`}
                  onClick={() => onDrop(w.name)}
                />
              )}
            </span>
            {!!c?.samples.length && (
              <span className="dg-samples">
                e.g. {c.samples.map((s) => s.name || s.id).join(", ")}
              </span>
            )}
          </li>
        );
      })}
    </ul>
  );
}

/** Words as text, values as chips: server text is never markup. */
export function Segments({ segments }: { segments: readonly Segment[] }) {
  return (
    <>
      {segments.map((s, i) =>
        "text" in s ? (
          <span key={i}>{s.text}</span>
        ) : !s.value ? null : (
          <span key={i} className="dg-chip">
            {s.value}
          </span>
        ),
      )}
    </>
  );
}

/** The values of a draft, the only thing of it a person edits. */
function ValueEditor({
  criteria,
  onChange,
}: {
  criteria: Criteria;
  onChange: (c: Criteria) => void;
}) {
  const slots = valueSlots(criteria);
  const [error, setError] = useState("");
  if (!slots.length) return null;
  return (
    <fieldset className="dg-values">
      <legend>Values you can change</legend>
      {slots.map((s) => (
        <label key={`${s.criterion}:${s.query}:${s.step}:${s.cond}`}>
          <span>
            {s.criterion} · {s.prop} {s.op}
          </span>
          <input
            aria-label={`${s.criterion} ${s.prop}`}
            defaultValue={String(s.value)}
            onBlur={(e) => {
              if (e.target.value === String(s.value)) return;
              const r = editValue(criteria, s, e.target.value);
              setError(r.ok ? "" : r.error);
              if (r.ok) onChange(r.value);
              else e.target.value = String(s.value);
            }}
          />
        </label>
      ))}
      {error && (
        <p role="alert" className="hf-form-error">
          {error}
        </p>
      )}
    </fieldset>
  );
}
