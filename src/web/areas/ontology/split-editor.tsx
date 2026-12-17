import "./split.css";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  CircleAlert,
  CircleCheck,
  LoaderCircle,
  Plus,
  Sparkles,
  Trash2,
} from "lucide-react";
import type * as wfe from "../../../shared/wfe";
import { sizeBucket, trackEvent } from "../../analytics";
import { capitalised, sentence } from "../../api";
import {
  Button,
  ButtonLink,
  DataGrid,
  FilterBar,
  FilterSelect,
  Panel,
  Select,
  Tag,
  plural,
} from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import {
  AiRefusal,
  SettingsLinked,
  useAiConfigured,
} from "../workspace/ai-gate";
import { readRevisionResult } from "./edit-model";
import type { AgentBundle } from "./model";
import { Callout, MakeCurrent } from "./parts";
import { PlanLiveNote, isPlanLive, usePlanLive } from "./plan-live";
import {
  isLive,
  ontologyQueries,
  proposeOntologySubgraphs,
  reviseOntologyVersion,
} from "./queries";
import { useOntology } from "./scope";
import type { Sources } from "./sources";
import {
  CANNOT_DIVIDE,
  canCreateSplit,
  cannotDivide,
  draftFromPartition,
  editorProblems,
  fixAll,
  isSplitOff,
  landings,
  mergeFindings,
  named,
  planProblems,
  reduce,
  splitProposal,
  startDraft,
  toPartition,
  typeSources,
  wouldLoop,
  type Action,
  type DraftId,
  type PlanDraft,
  type PlanProblem,
  type SplitRun,
  type TypeSource,
} from "./split-model";
import * as subgraphs from "./subgraphs";

// The split editor, on a version's Subgraphs tab: name and describe the
// subgraphs, give every type a home, say which subgraph uses which and what
// each exports, then Check the cut with Foundry and create the version. It
// changes nothing the version defines: the new version differs in its
// subgraphs only. The draft and the run are the version page's, so they
// outlive a look at another tab. Propose with the agent asks the agent for
// a cut (subgraphs:propose, a planning generation named by `?proposal=`, so
// a reload or the proposal's own page lands back here): once it succeeds,
// the draft starts from its partition (draftFromPartition) in place of
// whatever was there, and the parameter goes; a failure says why.

const PLACED = [
  ["rules", "Rule"],
  ["constraints", "Constraint"],
  ["relations", "Relation"],
] as const;

/** A sentence of the engine's, its `code` spans set as code. */
function Sentence({ text }: { text: string }) {
  return (
    <>
      {sentence(capitalised(text))
        .split("`")
        .map((part, i) => (i % 2 ? <code key={i}>{part}</code> : part))}
    </>
  );
}

const focus = (id: string) => {
  const el = document.getElementById(id);
  (el?.matches("input, button") ? el : el?.querySelector("button"))?.focus();
};

export function SplitEditor({
  bundle,
  version,
  sources,
  draft,
  setDraft,
  run,
  setRun,
  editsStaged,
  onClose,
}: {
  bundle: AgentBundle;
  version: wfe.OntologyVersion;
  sources: Sources;
  // The draft as edited so far; null until its first change.
  draft: PlanDraft | null;
  setDraft: (draft: PlanDraft | null) => void;
  run: SplitRun | null;
  setRun: (run: SplitRun | null) => void;
  // Edits are pending on the Edit tab: one revision carries one of the two.
  editsStaged: boolean;
  onClose: () => void;
}) {
  const { id: ws, notify } = useWorkspace(),
    { id: o } = useOntology(),
    qc = useQueryClient();
  const start = useMemo(() => startDraft(bundle), [bundle]);
  const current = draft ?? start;
  const [pending, setPending] = useState(false),
    [error, setError] = useState("");
  // A subgraph plan runs or holds (or the WFE said so): nothing is checked,
  // created or proposed over it.
  const planLive = usePlanLive(),
    [planRefused, setPlanRefused] = useState(false),
    planHeld = !!planLive || planRefused;
  // Its refusal holds until the plan the ontology then names has ended.
  useEffect(() => {
    if (!planLive) setPlanRefused(false);
  }, [planLive?.id]);
  const planRefusal = (e: unknown) => {
    if (!isPlanLive(e)) return false;
    setPlanRefused(true);
    void qc.invalidateQueries({ queryKey: [ws, "ontology", o] });
    return true;
  };
  const [search, setSearch] = useState(""),
    [inSubgraph, setInSubgraph] = useState(""),
    [fromSource, setFromSource] = useState("");
  const query = useQuery({
    ...ontologyQueries.generation(ws, o, run?.id || ""),
    enabled: !!run,
  });
  const versions = useQuery(ontologyQueries.versions(ws, o));
  const nextVersion =
    Math.max(0, ...(versions.data?.versions || []).map((v) => v.version || 0)) +
    1;
  const g = run ? query.data?.generation : undefined;
  // The version page ends the draft once a Create made a version.
  const created = !!g?.resultVersionId && !g.revision?.dryRun;

  // The agent's proposal, while one is named: polled until it ends, then
  // read into the draft once and dropped from the URL.
  const [params, setParams] = useSearchParams();
  const proposalId = params.get("proposal") || "";
  const proposalQuery = useQuery({
    ...ontologyQueries.generation(ws, o, proposalId),
    enabled: !!proposalId,
  });
  const pg = proposalId ? proposalQuery.data?.generation : undefined;
  const proposal = pg ? splitProposal(pg, version.id) : null;
  const [proposing, setProposing] = useState(false),
    [proposeError, setProposeError] = useState<unknown>(null),
    [proposalFailure, setProposalFailure] = useState(""),
    [fromAgent, setFromAgent] = useState(false);
  const aiReady = useAiConfigured();
  const dropProposal = () =>
    setParams(
      (p) => {
        const next = new URLSearchParams(p);
        next.delete("proposal");
        return next;
      },
      { replace: true },
    );
  useEffect(() => {
    if (proposalQuery.error) {
      setProposalFailure(sentence(proposalQuery.error.message));
      dropProposal();
      return;
    }
    if (!proposal || proposal.kind === "live") return;
    if (proposal.kind === "ready") {
      setDraft(draftFromPartition(bundle, proposal.partition));
      setRun(null);
      setError("");
      setFromAgent(true);
    } else if (proposal.kind === "failed") setProposalFailure(proposal.error);
    dropProposal();
  }, [proposal?.kind, pg?.id, proposalQuery.error]);
  const proposalLive =
    !!proposalId && (proposal?.kind === "live" || proposalQuery.isPending);
  async function propose() {
    setProposing(true);
    setProposeError(null);
    setProposalFailure("");
    setFromAgent(false);
    try {
      const response = await proposeOntologySubgraphs(ws, o, version.id);
      if (!response.generation)
        throw new Error("No proposal generation was returned. Try again.");
      qc.setQueryData(
        ontologyQueries.generation(ws, o, response.generation.id).queryKey,
        response,
      );
      setParams(
        (p) => {
          const next = new URLSearchParams(p);
          next.set("proposal", response.generation!.id);
          return next;
        },
        { replace: true },
      );
      void qc.invalidateQueries({
        queryKey: ontologyQueries.generations(ws, o).queryKey,
      });
    } catch (e) {
      if (!planRefusal(e)) setProposeError(e);
    } finally {
      setProposing(false);
    }
  }

  const own = useMemo(() => editorProblems(current), [current]),
    instant = useMemo(() => planProblems(bundle, current), [bundle, current]),
    landing = useMemo(() => landings(bundle, current), [bundle, current]),
    bySource = useMemo(() => typeSources(bundle), [bundle]);
  if (created)
    return (
      <SplitCreated
        versionId={g.resultVersionId!}
        parent={version}
        onDone={() => {
          setRun(null);
          onClose();
        }}
      />
    );
  if (!bundle.ontology.ok)
    return <p>Repair this draft with the agent before splitting it.</p>;
  const ontology = bundle.ontology.value;

  const valid = named(current);
  // What Check sends: only a draft with every name and description in place.
  const partition = valid && !own.length ? toPartition(valid) : null;
  const snapshot = partition && subgraphs.canonicalPartition(partition);
  const busy = pending || isLive(g) || proposalLive || proposing;
  // The run checked this very draft, and has ended.
  const checked = !!run && !!g && !busy && run.snapshot === snapshot;
  const result = checked
    ? readRevisionResult(g.revision?.resultJson, { split: true })
    : undefined;
  const ready = !busy && canCreateSplit(g, run, partition);
  const listed: PlanProblem[] =
    result?.status === "refused"
      ? mergeFindings(result.findings, instant)
      : instant;
  const dispatch = (action: Action) => {
    const next = reduce(current, action);
    if (next === current) return;
    setDraft(next);
    setError("");
  };
  const name = new Map(current.subgraphs.map((s) => [s.id, s.name]));
  const options = current.subgraphs.map((s) => ({
    value: s.id as string,
    label: s.name || "Unnamed",
  }));
  const count = (id: DraftId) =>
    [...current.home.values()].filter((h) => h === id).length;

  async function send(dryRun: boolean) {
    if (busy || !partition || !snapshot || editsStaged || planHeld) return;
    setPending(true);
    setError("");
    setRun(null);
    try {
      const response = await reviseOntologyVersion(ws, o, version.id, {
        partition,
        dryRun,
      });
      if (!response.generation)
        throw new Error("No revision generation was returned. Check again.");
      qc.setQueryData(
        ontologyQueries.generation(ws, o, response.generation.id).queryKey,
        response,
      );
      setRun({ id: response.generation.id, snapshot });
      void qc.invalidateQueries({
        queryKey: ontologyQueries.generations(ws, o).queryKey,
      });
    } catch (e) {
      // Splitting went off between the read and the click: the version is
      // read again, and with it goes the tab or its Edit split.
      if (isSplitOff(e)) {
        notify(sentence((e as Error).message), true);
        setDraft(null);
        void qc.invalidateQueries({
          queryKey: ontologyQueries.version(ws, o, version.id).queryKey,
        });
      } else if (!planRefusal(e)) setError(sentence((e as Error).message));
    } finally {
      setPending(false);
    }
  }

  const sourceLabel = (s: TypeSource) => {
    if (s.kind === "route") return `Documents · ${s.route}`;
    const m = sources.member(s.ref);
    return `${m.label} · ${m.table}`;
  };
  const sourceOptions = [
    ...new Map(
      [...bySource.values()].flat().map((s) => [s.key, sourceLabel(s)]),
    ),
  ].map(([value, label]) => ({ value, label }));
  const rows = ontology.types
    .map((t) => ({
      name: t.name,
      sources: bySource.get(t.name) || [],
      home: current.home.get(t.name)!,
      exported: current.exported.has(t.name),
    }))
    .filter(
      (r) =>
        r.name.toLowerCase().includes(search.trim().toLowerCase()) &&
        (!inSubgraph || r.home === inSubgraph) &&
        (!fromSource || r.sources.some((s) => s.key === fromSource)),
    );
  const placedRows = PLACED.flatMap(([kind, label]) =>
    ontology[kind].map((item) => ({ kind, label, name: item.name })),
  );
  const unplaced = new Set(
    listed.flatMap((p) =>
      p.boundary === "plan_unplaced" && p.itemId ? [p.itemId] : [],
    ),
  );
  const fixable = listed.some((p) => p.offers.length > 0);
  const blocked = editsStaged
    ? "Create or undo the pending edits on the Edit tab first."
    : own.length
      ? "Name and describe each subgraph to check."
      : "";
  const failure =
    error ||
    query.error?.message ||
    (checked && g.status === "ONTOLOGY_GENERATION_STATUS_FAILED" && !result
      ? sentence(g.error || "the split failed")
      : "");

  return (
    <div className="on-stack on-split">
      <header className="on-split-head">
        <div>
          <h2>
            {bundle.layout.kind === "split"
              ? "Edit split"
              : "Split into subgraphs"}
          </h2>
          <p className="on-muted">
            Group this version’s types into subgraphs. Checking changes nothing;
            creating makes version {nextVersion}, which differs from version{" "}
            {version.version} in its subgraphs only.
          </p>
        </div>
        <Button
          icon={Sparkles}
          disabled={busy || editsStaged || planHeld || aiReady === false}
          pending={proposing}
          title={
            planHeld
              ? "A subgraph plan is running: open it."
              : aiReady === false
                ? "Proposing needs an AI provider: choose one in Settings › AI models."
                : "The agent’s cut replaces what this editor holds."
          }
          onClick={() => void propose()}
        >
          Propose with the agent
        </Button>
      </header>
      {planHeld && <PlanLiveNote plan={planLive} />}
      {proposalLive && (
        <Callout
          icon={LoaderCircle}
          live
          title="The agent is proposing subgraphs"
          text="It reads this version’s types and the sources they come from, then groups them. The editor starts from its cut; nothing is created until you create the version."
        />
      )}
      <AiRefusal
        action="Proposing subgraphs"
        error={proposeError}
        ready={proposeError ? aiReady : true}
      >
        {!!proposeError && (
          <p role="alert" className="hf-form-error">
            <SettingsLinked
              text={sentence(capitalised((proposeError as Error).message))}
            />
          </p>
        )}
      </AiRefusal>
      {proposalFailure && (
        <Callout
          icon={CircleAlert}
          tone="danger"
          title="The agent proposed no split"
          text={<SettingsLinked text={proposalFailure} />}
          action={
            <Button
              size="sm"
              onClick={() => void propose()}
              disabled={busy || planHeld}
            >
              Propose again
            </Button>
          }
        />
      )}
      {fromAgent && !proposalFailure && (
        <p role="status" className="on-muted">
          Started from the agent’s proposal. Change what you like, check it,
          then create the version.
        </p>
      )}
      <fieldset disabled={busy} className="plain-fieldset on-stack">
        <Panel
          title="Subgraphs"
          subtitle="A subgraph reads another’s exported types only when it uses it."
          actions={
            <Button
              size="sm"
              icon={Plus}
              disabled={current.subgraphs.length >= subgraphs.MAX_SUBGRAPHS}
              title={
                current.subgraphs.length >= subgraphs.MAX_SUBGRAPHS
                  ? `An ontology has at most ${subgraphs.MAX_SUBGRAPHS} subgraphs.`
                  : undefined
              }
              onClick={() => {
                const next = reduce(current, { kind: "add" });
                if (next === current) return;
                setDraft(next);
                // Its name is the first thing asked of it.
                const { id } = next.subgraphs.at(-1)!;
                requestAnimationFrame(() => focus(`on-split-name-${id}`));
              }}
            >
              New subgraph
            </Button>
          }
        >
          <div className="on-split-subgraphs">
            {current.subgraphs.map((s, i) => {
              const mine = own.filter((p) => p.subgraph === s.id),
                wrongName = mine.find((p) => p.kind !== "description"),
                wrongText = mine.find((p) => p.kind === "description");
              const bytes = new TextEncoder().encode(
                s.description.trim(),
              ).length;
              const types = count(s.id),
                holds =
                  types > 0 ||
                  Object.values(current.placed).some((m) =>
                    [...m.values()].includes(s.id),
                  );
              const others = current.subgraphs.filter((x) => x.id !== s.id);
              return (
                <section
                  key={s.id}
                  className="on-split-subgraph"
                  aria-label={`Subgraph ${s.name || i + 1}`}
                >
                  <label className="hf-field">
                    <span>Name</span>
                    <input
                      id={`on-split-name-${s.id}`}
                      className="hf-mono"
                      value={s.name}
                      spellCheck={false}
                      autoCapitalize="off"
                      aria-invalid={!!wrongName || undefined}
                      onChange={(e) =>
                        dispatch({
                          kind: "rename",
                          subgraph: s.id,
                          name: e.target.value,
                        })
                      }
                    />
                    {wrongName && (
                      <small className="on-error-text">
                        {wrongName.kind === "name_taken"
                          ? "Another subgraph has this name."
                          : s.name
                            ? "Lower-case letters, digits or _, starting with a letter."
                            : "Name this subgraph."}
                      </small>
                    )}
                  </label>
                  <label className="hf-field">
                    <span>Description</span>
                    <input
                      id={`on-split-description-${s.id}`}
                      value={s.description}
                      placeholder="What it holds, in a sentence or two"
                      aria-invalid={!!wrongText || undefined}
                      onChange={(e) =>
                        dispatch({
                          kind: "describe",
                          subgraph: s.id,
                          description: e.target.value,
                        })
                      }
                    />
                    <small
                      className={
                        bytes > subgraphs.MAX_DESCRIPTION_BYTES
                          ? "on-error-text"
                          : undefined
                      }
                    >
                      {bytes} of {subgraphs.MAX_DESCRIPTION_BYTES} bytes
                    </small>
                  </label>
                  <div className="on-split-subgraph-end">
                    <Tag>{plural(types, "type")}</Tag>
                    <Button
                      size="sm"
                      variant="ghost"
                      icon={Trash2}
                      disabled={holds || current.subgraphs.length === 1}
                      title={
                        current.subgraphs.length === 1
                          ? "A split has at least one subgraph."
                          : holds
                            ? "Move what it holds to another subgraph first."
                            : undefined
                      }
                      onClick={() =>
                        dispatch({ kind: "remove", subgraph: s.id })
                      }
                    >
                      Delete
                    </Button>
                  </div>
                  {others.length > 0 && (
                    <div
                      className="on-split-uses"
                      role="group"
                      aria-label={`${s.name || "This subgraph"} uses`}
                    >
                      <span>Uses</span>
                      {others.map((x) => {
                        const on = s.uses.has(x.id),
                          loops = !on && wouldLoop(current, s.id, x.id);
                        return (
                          <label
                            key={x.id}
                            className="checkbox"
                            title={
                              loops
                                ? `${x.name || "It"} already uses ${s.name || "this subgraph"}`
                                : undefined
                            }
                          >
                            <input
                              type="checkbox"
                              checked={on}
                              disabled={loops}
                              onChange={(e) =>
                                dispatch({
                                  kind: "use",
                                  subgraph: s.id,
                                  uses: x.id,
                                  on: e.target.checked,
                                })
                              }
                            />
                            {x.name || "Unnamed"}
                          </label>
                        );
                      })}
                    </div>
                  )}
                </section>
              );
            })}
          </div>
        </Panel>
        <Panel title="Types" padded={false}>
          <FilterBar
            className="on-split-filters"
            search={{
              value: search,
              onChange: setSearch,
              placeholder: "Search types",
            }}
            count={
              rows.length === ontology.types.length
                ? plural(rows.length, "type")
                : `${rows.length} of ${plural(ontology.types.length, "type")}`
            }
            actions={
              current.subgraphs.length > 1 && (
                <Select
                  label={`Move the ${rows.length} shown to`}
                  value=""
                  placeholder={`Move the ${rows.length} shown to…`}
                  disabled={!rows.length}
                  align="end"
                  onChange={(to) =>
                    dispatch({
                      kind: "moveMany",
                      types: rows.map((r) => r.name),
                      to: to as DraftId,
                    })
                  }
                  options={options}
                />
              )
            }
          >
            {current.subgraphs.length > 1 && (
              <FilterSelect
                label="Subgraph"
                value={inSubgraph}
                onChange={setInSubgraph}
                options={[{ value: "", label: "All" }, ...options]}
              />
            )}
            {sourceOptions.length > 1 && (
              <FilterSelect
                label="Source"
                value={fromSource}
                onChange={setFromSource}
                options={[{ value: "", label: "All" }, ...sourceOptions]}
              />
            )}
          </FilterBar>
          <DataGrid
            label="Types"
            rows={rows}
            getRowKey={(r) => r.name}
            rowHeight={48}
            maxHeight={440}
            emptyText="No type matches."
            columns={[
              {
                key: "name",
                label: "Type",
                width: 200,
                render: (r) => <span className="hf-mono">{r.name}</span>,
              },
              {
                key: "sources",
                label: "Source",
                type: "string",
                width: 240,
                sortValue: (r) => r.sources.map(sourceLabel).join(", "),
                render: (r) => {
                  const text = r.sources.map(sourceLabel).join(", ");
                  return (
                    <span className="on-cell-text" title={text}>
                      {text || "—"}
                    </span>
                  );
                },
              },
              {
                key: "home",
                label: "Subgraph",
                type: "string",
                width: 200,
                sortValue: (r) => name.get(r.home),
                render: (r) => (
                  <Select
                    label={`Subgraph of ${r.name}`}
                    value={r.home as string}
                    onChange={(to) =>
                      dispatch({
                        kind: "move",
                        type: r.name,
                        to: to as DraftId,
                      })
                    }
                    options={options}
                  />
                ),
              },
              {
                key: "exported",
                label: "Exported",
                type: "boolean",
                width: 120,
                render: (r) => (
                  <label className="checkbox">
                    <input
                      type="checkbox"
                      checked={r.exported}
                      aria-label={`Export ${r.name}`}
                      onChange={(e) =>
                        dispatch({
                          kind: "export",
                          type: r.name,
                          on: e.target.checked,
                        })
                      }
                    />
                  </label>
                ),
              },
            ]}
          />
        </Panel>
        {placedRows.length > 0 && (
          <Panel
            title="Rules, constraints and relations"
            subtitle="Left to Foundry, each stays where it is or goes beside what it reads."
          >
            <div className="on-split-placed">
              {placedRows.map((r) => {
                const lands = landing[r.kind].get(r.name),
                  item = `${r.label.toLowerCase()}.${r.name}`;
                return (
                  <div
                    key={item}
                    id={`on-split-item-${item}`}
                    className="on-split-placed-row"
                  >
                    <span className="hf-mono">{r.name}</span>
                    <Tag>{r.label}</Tag>
                    {unplaced.has(item) && (
                      <Tag tone="warning">Needs a subgraph</Tag>
                    )}
                    <Select
                      label={`Subgraph of ${r.label.toLowerCase()} ${r.name}`}
                      value={
                        (current.placed[r.kind].get(r.name) ?? "") as string
                      }
                      align="end"
                      onChange={(to) =>
                        dispatch({
                          kind: "place",
                          item: r.kind,
                          name: r.name,
                          to: (to || null) as DraftId | null,
                        })
                      }
                      options={[
                        {
                          value: "",
                          label: lands
                            ? `Leave to Foundry · ${lands}`
                            : "Leave to Foundry",
                        },
                        ...options,
                      ]}
                    />
                  </div>
                );
              })}
            </div>
          </Panel>
        )}
        {(own.length > 0 || listed.length > 0) && (
          <Panel
            title="Problems"
            subtitle={
              result?.status === "refused" && !instant.length
                ? "Foundry found problems this page did not."
                : undefined
            }
            actions={
              fixable && (
                <Button
                  size="sm"
                  onClick={() => {
                    const fixed = fixAll(bundle, current);
                    if (!fixed.applied) return;
                    trackEvent("split_fix_applied", {
                      boundary: "all",
                      fixes: sizeBucket(fixed.applied),
                    });
                    setDraft(fixed.draft);
                  }}
                >
                  Fix all
                </Button>
              )
            }
          >
            <ul className="on-split-problems" aria-label="Problems">
              {own.map((p) => {
                const field = p.kind === "description" ? "description" : "name";
                return (
                  <ProblemRow
                    key={`${p.subgraph}:${p.kind}`}
                    message={p.message}
                  >
                    <Button
                      size="sm"
                      onClick={() => focus(`on-split-${field}-${p.subgraph}`)}
                    >
                      Edit
                    </Button>
                  </ProblemRow>
                );
              })}
              {listed.map((p, i) => (
                <ProblemRow key={i} message={p.message}>
                  {p.offers.map((offer) => (
                    <Button
                      key={offer.label}
                      size="sm"
                      onClick={() => {
                        // A fix is offered only for a rule the cut breaks.
                        if (p.boundary)
                          trackEvent("split_fix_applied", {
                            boundary: p.boundary,
                            fixes: "1",
                          });
                        setDraft(
                          offer.fixes.reduce(
                            (d, fix) => reduce(d, { kind: "fix", fix }),
                            current,
                          ),
                        );
                      }}
                    >
                      {offer.label}
                    </Button>
                  ))}
                  {p.boundary === "plan_unplaced" && p.itemId && (
                    <Button
                      size="sm"
                      onClick={() => focus(`on-split-item-${p.itemId}`)}
                    >
                      Choose its subgraph
                    </Button>
                  )}
                </ProblemRow>
              ))}
            </ul>
            {cannotDivide(listed) && (
              <p className="on-muted on-split-note">{CANNOT_DIVIDE}</p>
            )}
          </Panel>
        )}
      </fieldset>
      {failure && (
        <p role="alert" className="hf-form-error">
          {failure}
        </p>
      )}
      <p role="status" className="on-muted">
        {busy
          ? g && !g.revision?.dryRun
            ? `Creating version ${nextVersion}…`
            : "Checking the split…"
          : result?.status === "revised"
            ? `Checked. Version ${nextVersion} can be created.`
            : result?.status === "refused"
              ? "Foundry refused this split. Fix the problems above and check again."
              : blocked}
      </p>
      <div className="hf-form-actions">
        <Button
          variant={ready ? "secondary" : "primary"}
          disabled={!partition || busy || editsStaged || planHeld}
          pending={busy && (!g || !!g.revision?.dryRun)}
          onClick={() => void send(true)}
        >
          Check
        </Button>
        <Button
          variant={ready ? "primary" : "secondary"}
          disabled={!ready || editsStaged || planHeld}
          pending={busy && !!g && !g.revision?.dryRun}
          onClick={() => void send(false)}
        >
          Create version {nextVersion}
        </Button>
        <Button
          variant="ghost"
          disabled={busy}
          onClick={() => {
            setDraft(null);
            setRun(null);
            onClose();
          }}
        >
          Discard
        </Button>
      </div>
    </div>
  );
}

function ProblemRow({
  message,
  children,
}: {
  message: string;
  children: ReactNode;
}) {
  return (
    <li className="on-split-problem">
      <p>
        <Sentence text={message} />
      </p>
      <div className="on-split-fixes">{children}</div>
    </li>
  );
}

/** "Version 4 created": what it is, with Make current and a way to it. */
function SplitCreated({
  versionId,
  parent,
  onDone,
}: {
  versionId: string;
  parent: wfe.OntologyVersion;
  onDone: () => void;
}) {
  const { id: ws } = useWorkspace(),
    { id: o, ontology } = useOntology();
  const made = useQuery(ontologyQueries.version(ws, o, versionId));
  const v = made.data?.version,
    currentId = ontology.currentVersionId || "";
  return (
    <Callout
      icon={CircleCheck}
      title={`Version ${v?.version ?? "…"} created`}
      text={`It differs from version ${parent.version} in its subgraphs only.`}
      action={
        <span className="on-card-actions">
          {v && (
            <MakeCurrent
              version={{ ...v, isCurrent: currentId === v.id }}
              currentId={currentId}
              size="sm"
            />
          )}
          <ButtonLink size="sm" to={paths.version(o, versionId)}>
            View version {v?.version ?? ""}
          </ButtonLink>
          <Button size="sm" variant="ghost" onClick={onDone}>
            Done
          </Button>
        </span>
      }
    />
  );
}
