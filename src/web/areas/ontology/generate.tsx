import { useEffect, useState } from "react";
import {
  Link,
  useLocation,
  useNavigate,
  useSearchParams,
} from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Sparkles, Split } from "lucide-react";
import { ApiError, errorText } from "../../api";
import {
  Button,
  ButtonLink,
  EmptyState,
  Page,
  PageHeader,
  Section,
  Segmented,
  SkeletonText,
  formatDate,
} from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { connectorsQuery } from "../data/data-api";
import { SignInReturn } from "../data/sign-in";
import { readPicks } from "../data/sign-ins";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import {
  AiGate,
  AiRefusal,
  SettingsLinked,
  useAiConfigured,
} from "../workspace/ai-gate";
import { GoalPanel, SourcesPicker, type EventChoices } from "./generate-parts";
import {
  MAX_GOAL,
  STEP_COPY,
  generationSources,
  startingEventSources,
  startingGoal,
  startingSets,
} from "./model";
import { PlanAdvice } from "./plan-advice";
import { PlanLiveNote, isPlanLive, usePlanLive } from "./plan-live";
import {
  MODE_WORDS,
  adviceRequest,
  generateModes,
  modeChoices,
  modeOf,
  stoppedText,
  type GenerateMode,
} from "./plan-forms";
import {
  generateOntology,
  isUnderWay,
  isWaiting,
  ontologyQueries,
  planQueries,
  proposeOntologyPlan,
} from "./queries";
import { isSampleConnector, isSampleSet } from "./sample";
import { ontologyName, useOntology } from "./scope";
import { SubgraphPlanForm } from "./subgraph-plan";
import { useSampleOntology } from "./use-sample-ontology";

// /ontology/:ontologyId/generate: a new version of an ontology, drafted from
// the questions to answer and sources to read, in one step as the new-ontology
// wizard's: the connectors whose synced tables to draft from, the API
// sources and the document sets (./generate-parts.tsx, shared with the
// wizard, which connects and uploads in place). Any will do: someone with
// only documents drafts from them, and none of the connectors chosen sends
// `noConnectors` (generationSources checks it all, as the wizard does). The
// connectors start as every synced one, or a link's (`connectors=` with
// none is none); the current version's sets are chosen (none for a first
// generation) unless a link's prefill says otherwise, once both have
// loaded: until then the sets can't be picked and nothing is generated, so
// an unloaded choice never goes out as none. They become the new version's
// scope: the agent reads each set's table files that have been read as
// tables, and the newest few of its other documents (at most 20 sets,
// hosted), and drafts the routes that say what they fill. An API source's own set is
// never among them: the API sources start the same way
// (startingEventSources), a link's (`event_sources=`, none for none), else
// those the current version's generation read (and, beside either, the one a
// source's setup adds, `add_event_source=`), through mappings (its
// tables) or by extraction (its sets), once the connectors, the sets, the
// version and its generation have loaded. A generation that can't be read
// starts with none. Connecting by signing in leaves the page: its callback
// comes back here with what was chosen (SignInReturn's picks, as router
// state, which a long goal can't outgrow as a link would), the connector it
// made among them. The goal starts as the one before a sign-in's round
// trip, else a link's (`goal=`), else the goal of the generation that
// drafted the current version (startingGoal), so a new draft carries on
// from it; until that generation is read (or can't be), the goal waits and
// nothing is generated.
//
// Where the deployment drafts subgraphs (the ontologies list's
// subgraphPlans), a control above says how (plan-forms.ts generateModes,
// by the ontology's newest finished version, `?mode=`; a newer draft that
// stopped early is said, not built on): with none, One draft or Plan
// subgraphs, where the agent proposes a plan from the same goal and
// sources (plans:propose) and its proposal's page opens, with the advice
// on planning shown for the goal (./plan-advice.tsx); with a split one,
// One draft, Add a subgraph or Redraft a subgraph
// (./subgraph-plan.tsx, `?subgraph=` the one a redraft starts on), which
// make a plan and open it; with an unsplit one, Plan subgraphs is disabled
// until the version is split, linking to its split editor. While a plan of
// the ontology runs or holds, nothing here starts: it links to the plan; a
// proposed plan, which planning anew replaces, is said so first.

export function GeneratePage() {
  const { id, role } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    navigate = useNavigate(),
    qc = useQueryClient(),
    [params, setParams] = useSearchParams(),
    sample = useSampleOntology(),
    keepSample = sample?.id === o,
    // What was chosen before a sign-in's round trip, when it is back.
    back = readPicks(
      (useLocation().state as { picks?: unknown } | null)?.picks,
    );
  const connectors = useQuery(connectorsQuery(id)),
    generations = useQuery(ontologyQueries.generations(id, o)),
    sets = useQuery(documentSetQueries.list(id)),
    documents = useQuery(documentQueries.workspace(id)),
    current = useQuery({
      ...ontologyQueries.version(id, o, ontology.currentVersionId || ""),
      enabled: !!ontology.currentVersionId,
    });
  const setChoices = sets.data?.filter((s) => keepSample || !isSampleSet(s));
  // The chosen sets start as before a sign-in's round trip, else the
  // prefill's, else the current version's, once what they come from has
  // loaded; null until then.
  const prefill = params.get("sets"),
    fromCurrent = prefill === null && !!ontology.currentVersionId;
  const setsLoaded =
    !!sets.data && sample !== undefined && (!fromCurrent || !!current.data);
  const [chosenSets, setChosenSets] = useState<Set<string> | null>(() =>
    back?.setIds ? new Set(back.setIds) : null,
  );
  useEffect(() => {
    if (setsLoaded && chosenSets === null)
      setChosenSets(
        new Set(
          startingSets(
            prefill,
            current.data?.version?.documentSetIds,
            setChoices!,
          ),
        ),
      );
  }, [setsLoaded]);
  // The generation that drafted the current version: the API sources and
  // the goal start from it.
  const draftedBy = current.data?.version?.generationId,
    drafted = useQuery({
      ...ontologyQueries.generation(id, o, draftedBy || ""),
      enabled: !!draftedBy,
    }),
    // Read, or known not to be: a version or generation that can't be read
    // gives nothing to start from.
    draftedRead =
      !ontology.currentVersionId ||
      !!current.error ||
      (!!current.data && (!draftedBy || !!drafted.data || !!drafted.error));
  // The chosen API sources start as before a sign-in's round trip, else
  // the prefill's, else those the current version's generation read; null
  // until what they come from has loaded.
  const eventsPrefill = params.get("event_sources");
  // A source just made may be missing from the connectors read before it.
  const eventsAdded = params.get("add_event_source"),
    eventsLoaded =
      !!connectors.data &&
      !!sets.data &&
      (eventsPrefill !== null || draftedRead) &&
      (!connectors.isFetching ||
        !eventsAdded ||
        !!connectors.data.connectors?.some((c) =>
          eventsAdded.startsWith(`${c.id}:`),
        ));
  const [chosenEvents, setChosenEvents] = useState<EventChoices | null>(() =>
    back?.eventSources ? new Map(back.eventSources) : null,
  );
  useEffect(() => {
    if (eventsLoaded && chosenEvents === null)
      setChosenEvents(
        startingEventSources(
          eventsPrefill,
          (eventsPrefill === null && drafted.data?.generation) || undefined,
          connectors.data!.connectors || [],
          sets.data!,
          eventsAdded,
        ),
      );
  }, [eventsLoaded]);
  // null until the goal it starts from is known.
  const goalLink = params.get("goal");
  const [goalText, setGoal] = useState<string | null>(() =>
    typeof back?.goal === "string" || goalLink !== null
      ? startingGoal(back?.goal ?? undefined, goalLink, undefined)
      : null,
  );
  useEffect(() => {
    if (draftedRead && goalText === null)
      setGoal(startingGoal(undefined, null, drafted.data?.generation));
  }, [draftedRead]);
  const goal = goalText ?? "";
  // The WFE counts characters (code points), not UTF-16 units.
  const goalChars = [...goal.trim()].length;
  // Chosen connectors; by default every synced one (or the ones asked for).
  const [chosen, setChosen] = useState<Set<string> | null>(() => {
    if (back) return back.connectorIds && new Set(back.connectorIds);
    const wanted = params.get("connectors");
    return wanted === null ? null : new Set(wanted.split(",").filter(Boolean));
  });
  const [error, setError] = useState<unknown>(null),
    [pending, setPending] = useState(false);
  // How it drafts: the deployment's flag, then the newest finished version,
  // read alone (Add and Redraft start from its subgraphs' sources).
  const list = useQuery(ontologyQueries.list(id)),
    versions = useQuery(ontologyQueries.versions(id, o)),
    base = useQuery({
      ...ontologyQueries.finishedBase(id, o, versions.data?.versions || []),
      enabled: !!list.data?.subgraphPlans && !!versions.data,
    }),
    modes = generateModes(list.data?.subgraphPlans, base.data),
    mode = modeOf(params.get("mode"), modes),
    setMode = (next: GenerateMode) => {
      setError(null);
      setParams(
        (p) => {
          const q = new URLSearchParams(p);
          if (next === "draft") q.delete("mode");
          else q.set("mode", next);
          return q;
        },
        { replace: true },
      );
    };
  // The goal of the generation that drafted it, for Add and Redraft.
  const subgraphMode = mode === "add" || mode === "redraft",
    baseVersion = base.data?.version,
    baseBy = baseVersion?.generationId || "",
    baseGeneration = useQuery({
      ...ontologyQueries.generation(id, o, baseBy),
      enabled: subgraphMode && !!baseBy,
    });
  // A plan of the ontology: running or holding, nothing starts here; one
  // proposed is replaced by a new plan.
  const livePlan = ontology.livePlan,
    planRuns = usePlanLive(),
    proposed = useQuery({
      ...planQueries.plan(id, o, livePlan?.id || ""),
      enabled: livePlan?.state === "proposed" && mode !== "draft",
    }),
    replacing =
      livePlan?.state === "proposed" && proposed.data?.plan?.createdAt
        ? formatDate(proposed.data.plan.createdAt)
        : null;
  // Locally, drafting waits for an AI provider: the WFE refuses it until an
  // owner chooses one.
  const aiReady = useAiConfigured();
  const sources = generationSources(
    {
      connectorIds: chosen,
      eventSources: chosenEvents || new Map(),
      setIds: chosenSets || new Set(),
    },
    {
      connectors: connectors.data?.connectors?.filter(
        (c) => keepSample || !isSampleConnector(c),
      ),
      sets: setChoices,
      documents: documents.data,
    },
  );
  const live = generations.data?.generations?.find(isUnderWay);
  const crumbs = [
    { label: "Ontologies", to: paths.ontologies() },
    { label: ontologyName(ontology), to: paths.ontology(o) },
  ];

  if (!canManage(role))
    return (
      <Page width="narrow">
        <PageHeader breadcrumbs={crumbs} title="Generate an ontology" />
        <EmptyState
          icon={Sparkles}
          title="Only owners and admins can generate"
          text="Ask an owner or admin of this workspace to draft a new version."
          action={
            <ButtonLink to={paths.ontology(o)}>Back to the ontology</ButtonLink>
          }
        />
      </Page>
    );

  const submit = async () => {
    setPending(true);
    setError(null);
    try {
      const body = { goal: goal.trim() || undefined, ...sources.request };
      const res =
        mode === "plan"
          ? await proposeOntologyPlan(id, o, body, "generate")
          : await generateOntology(id, o, body);
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      navigate(paths.generation(o, res.generation!.id));
    } catch (e) {
      setError(e);
      // A plan someone started meanwhile: the ontology says which.
      if (isPlanLive(e))
        void qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      if (e instanceof ApiError && e.status === 409)
        void qc.invalidateQueries({
          queryKey: [id, "ontology", o, "generations"],
        });
    } finally {
      setPending(false);
    }
  };

  const state = sources.state;
  // What keeps anything from starting here: a plan running or holding.
  const planBlock = planRuns && <PlanLiveNote plan={planRuns} />;
  const choices = modeChoices(modes);
  const modeControl = choices.length > 0 && (
    <div className="on-generate-modes">
      <Segmented
        label="How to draft"
        value={mode}
        onChange={(v) => setMode(v as GenerateMode)}
        options={choices.map((c) => ({
          value: c.mode,
          label: MODE_WORDS[c.mode],
          disabled: c.disabled,
          title: c.disabled
            ? "Split this version into subgraphs first"
            : undefined,
        }))}
      />
      {modes.kind === "unsplit" && (
        <p className="on-muted">
          {base.data?.stopped.length
            ? `To plan subgraphs, split version ${baseVersion?.version}, the newest finished one, into subgraphs first.`
            : "To plan subgraphs, split this version into subgraphs first."}{" "}
          <Link to={paths.splitEditor(o, modes.versionId)}>
            Split it with the agent
          </Link>
        </p>
      )}
      {((modes.kind === "first" && mode === "plan") || subgraphMode) &&
        base.data &&
        stoppedText(base.data) && (
          <p className="on-muted" role="note">
            {stoppedText(base.data)}
          </p>
        )}
      {modes.kind === "first" && (
        <PlanAdvice
          request={
            goalText !== null && state.kind === "ready"
              ? adviceRequest(goal, sources.request)
              : null
          }
        />
      )}
    </div>
  );
  // Add and Redraft: their form, once the goal of the generation that
  // drafted the version they build on is read.
  const subgraphBody = () => {
    if (!baseVersion || (baseBy && baseGeneration.isPending))
      return <SkeletonText lines={6} />;
    return (
      <SubgraphPlanForm
        key={`${mode}:${baseVersion.id}`}
        kind={mode as "add" | "redraft"}
        version={baseVersion}
        startingGoal={baseGeneration.data?.generation?.goal?.trim() || ""}
        subgraph={params.get("subgraph") || undefined}
        keepSample={keepSample}
        replacing={replacing}
        blocked={
          planBlock ||
          (aiReady === false && <AiGate action="Drafting subgraphs" />) ||
          undefined
        }
        onCancel={() => navigate(paths.ontology(o))}
      />
    );
  };
  const subtitle = {
    draft:
      "Foundry’s agent reads your synced tables and documents and drafts the types, links and mappings between them. The draft becomes a new version; your current one stays until you choose otherwise.",
    plan: "Foundry’s agent reads your synced tables and documents and proposes subgraphs to draft one at a time, each building on the last. You review the plan before anything is drafted.",
    add: `Draft one new subgraph over version ${baseVersion?.version ?? ""}. Every other subgraph stays exactly as it is.`,
    redraft: `Redraft one subgraph of version ${baseVersion?.version ?? ""}; every other subgraph stays exactly as it is. A redraft can only add to what other subgraphs read of it.`,
  }[mode];
  // A ?mode= link waits for the modes (the flag, then the versions) before
  // it shows anything, so no One draft form shows in the meantime; a read
  // that failed says so with a retry rather than waiting for ever.
  const linked = params.has("mode"),
    modesFailed = linked && (list.isError || versions.isError || base.isError),
    waiting =
      linked && !modesFailed && (list.isPending || modes.kind === "loading");
  // No <form>: the pickers open the Data area's connection form, a form of
  // its own, whose submit would bubble to this one.
  return (
    <SignInReturn.Provider
      value={{
        path: paths.generate(o, mode === "plan" ? { mode } : undefined),
        picks: {
          // Unknown yet, it is read again on the way back.
          goal: goalText,
          connectorIds: chosen && [...chosen],
          eventSources: chosenEvents && [...chosenEvents],
          setIds: chosenSets && [...chosenSets],
        },
      }}
    >
      <Page width={subgraphMode ? "default" : "narrow"}>
        <PageHeader
          breadcrumbs={crumbs}
          title={mode === "draft" ? "Generate an ontology" : MODE_WORDS[mode]}
          subtitle={subtitle}
        />
        {modesFailed ? (
          <EmptyState
            icon={Sparkles}
            title="Couldn’t read how this ontology drafts"
            text={errorText(list.error ?? versions.error ?? base.error)}
            action={
              <Button
                pending={
                  list.isFetching || versions.isFetching || base.isFetching
                }
                onClick={() => {
                  if (list.isError) void list.refetch();
                  if (versions.isError) void versions.refetch();
                  if (base.isError) void base.refetch();
                }}
              >
                Retry
              </Button>
            }
          />
        ) : waiting ? (
          <SkeletonText lines={6} />
        ) : subgraphMode ? (
          <div className="on-stack">
            {modeControl}
            {subgraphBody()}
          </div>
        ) : (
          <div className="on-stack">
            {modeControl}
            <GoalPanel
              goal={goalText}
              setGoal={setGoal}
              ontology={ontology.name || ""}
              chosen={chosen}
              chosenEvents={chosenEvents}
              chosenSets={chosenSets}
              keepSample={keepSample}
            />
            <Section
              id="on-sources"
              title={STEP_COPY.sources.title}
              description={STEP_COPY.sources.text}
            >
              <SourcesPicker
                chosen={chosen}
                setChosen={setChosen}
                chosenEvents={chosenEvents}
                setChosenEvents={setChosenEvents}
                chosenSets={chosenSets}
                setChosenSets={setChosenSets}
                failed={
                  fromCurrent && !current.data && current.error
                    ? {
                        error: current.error,
                        retry: () => void current.refetch(),
                      }
                    : null
                }
                keepSample={keepSample}
              />
            </Section>
            <div className="on-generate-foot">
              <p className="on-muted" role="status">
                {state.kind === "ready"
                  ? `${state.summary}.`
                  : state.kind === "blocked"
                    ? state.reason
                    : "…"}
              </p>
              {state.kind === "ready" && state.note && (
                <p className="on-muted">{state.note}</p>
              )}
              {live && (
                <p className="on-muted">
                  {isWaiting(live)
                    ? "A generation is waiting for answers to the agent’s questions."
                    : `A generation is already ${
                        live.status === "ONTOLOGY_GENERATION_STATUS_RUNNING"
                          ? "running"
                          : "queued"
                      }.`}{" "}
                  <Link to={paths.generation(o, live.id)}>
                    {isWaiting(live) ? "Answer them" : "See its progress"}
                  </Link>
                </p>
              )}
              {mode === "plan" && replacing && (
                <p className="on-muted">
                  This replaces the proposed plan from {replacing}.
                </p>
              )}
              {planBlock}
              <AiRefusal
                action={
                  mode === "plan"
                    ? "Proposing subgraphs"
                    : "Generating an ontology"
                }
                error={error}
                ready={aiReady}
              >
                {!!error &&
                  !planBlock &&
                  (isPlanLive(error) ? (
                    <PlanLiveNote plan={planRuns} />
                  ) : (
                    <p className="hf-form-error" role="alert">
                      <SettingsLinked text={errorText(error)} />
                    </p>
                  ))}
              </AiRefusal>
              <div className="hf-form-actions">
                <ButtonLink to={paths.ontology(o)}>Cancel</ButtonLink>
                <Button
                  variant="primary"
                  icon={mode === "plan" ? Split : Sparkles}
                  pending={pending}
                  disabled={
                    state.kind !== "ready" ||
                    goalChars > MAX_GOAL ||
                    goalText === null ||
                    chosenSets === null ||
                    chosenEvents === null ||
                    aiReady === false ||
                    !!planBlock
                  }
                  onClick={() => void submit()}
                >
                  {mode === "plan" ? "Propose subgraphs" : "Generate"}
                </Button>
              </div>
            </div>
          </div>
        )}
      </Page>
    </SignInReturn.Provider>
  );
}
