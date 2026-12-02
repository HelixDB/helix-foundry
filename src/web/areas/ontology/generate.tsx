import { useEffect, useId, useMemo, useState } from "react";
import {
  Link,
  useLocation,
  useNavigate,
  useSearchParams,
} from "react-router-dom";
import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { Layers, RotateCcw, Sparkles, TriangleAlert } from "lucide-react";
import { ApiError, sentence } from "../../api";
import {
  Button,
  ButtonLink,
  EmptyState,
  Page,
  PageHeader,
  Section,
  Select,
  SkeletonText,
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
  AiRefusal,
  SettingsLinked,
  useAiConfigured,
} from "../workspace/ai-gate";
import { ChoiceCard } from "../workspace/choice-card";
import { versionFormat } from "./format";
import { GoalPanel, SourcesPicker, type EventChoices } from "./generate-parts";
import {
  MAX_GOAL,
  STEP_COPY,
  baseChoices,
  baseRefusal,
  droppedSources,
  droppedText,
  generationSources,
  modeRequest,
  modeText,
  readAgentBundle,
  startingEventSources,
  startingGoal,
  startingMode,
  startingSets,
  type BaseChoice,
  type GenerateMode,
} from "./model";
import { Callout } from "./parts";
import {
  generateOntology,
  isUnderWay,
  isWaiting,
  ontologyQueries,
} from "./queries";
import { isSampleConnector, isSampleSet } from "./sample";
import { ontologyName, useOntology } from "./scope";
import { useSources } from "./sources";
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
// tables, and the newest few of its other documents, at most 20 sets, and
// drafts the routes that say what they fill. An API source's own set is
// never among them: the API sources start the same way
// (startingEventSources), a link's (`event_sources=`, none for none), else
// those the current version's generation read, through mappings (its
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
// An ontology with versions chooses how the agent drafts (ModeChoice):
// building on a version, the current one unless a link (`base=`) or the
// person names another, or starting over from the sources
// (`from_scratch=1`). Only finished agent drafts can be built on
// (baseRefusal, the WFE's rule): the agent-draft versions are read for
// their definitions, the newest BASE_READS of them, the current version and
// a link's base, and those that can't be built on aren't offered. With
// none, building is off, saying why, and the draft starts over. The choice
// is always sent (modeRequest: the base's id, or `fromScratch`), so the
// generation does what the page showed; the current version's read must
// answer first, since the default hangs on it. Unticking a source the base
// reads warns that the draft drops what it fills (droppedSources).

// How many agent-draft versions, newest first, are read to offer as bases.
const BASE_READS = 20;

export function GeneratePage() {
  const { id, role } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    navigate = useNavigate(),
    qc = useQueryClient(),
    [params] = useSearchParams(),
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
  // How it drafts: the versions it may build on, read for their definitions.
  const baseLink = params.get("base"),
    scratchLink = params.get("from_scratch") === "1";
  const versions = useQuery(ontologyQueries.versions(id, o)),
    listed = versions.data?.versions || [];
  const toRead = useMemo(() => {
    const ids = listed
      .filter((v) => versionFormat(v) === "agent_bundle")
      .slice(0, BASE_READS)
      .map((v) => v.id);
    // The current version, however old: the default is to build on it.
    const currentId = ontology.currentVersionId;
    if (currentId && !ids.includes(currentId)) ids.push(currentId);
    if (
      baseLink &&
      listed.some((v) => v.id === baseLink) &&
      !ids.includes(baseLink)
    )
      ids.push(baseLink);
    return ids;
  }, [versions.data, baseLink, ontology.currentVersionId]);
  const reads = useQueries({
    queries: toRead.map((v) => ontologyQueries.version(id, o, v)),
  });
  const read = new Map(
    reads.flatMap((r) =>
      r.data?.version ? [[r.data.version.id, r.data.version] as const] : [],
    ),
  );
  // The current version's read, which must answer: whether the draft builds
  // on it by default hangs on it.
  const currentRead = ontology.currentVersionId
      ? reads[toRead.indexOf(ontology.currentVersionId)]
      : undefined,
    currentFailed = !!currentRead?.error && !currentRead.data;
  // Known once the list and every read have answered (a failed read isn't
  // offered, but the current version's is retried first; generations that
  // can't be read only leave the labels short).
  const basesKnown =
    !currentFailed &&
    !!versions.data &&
    (!!generations.data || !!generations.error) &&
    reads.every((r) => !r.isPending);
  const bases = basesKnown
    ? baseChoices(listed, read, generations.data?.generations || [])
    : [];
  const [mode, setMode] = useState<GenerateMode | null>(null),
    [modeNote, setModeNote] = useState("");
  useEffect(() => {
    if (!basesKnown || mode) return;
    const start = startingMode(
      { base: baseLink, fromScratch: scratchLink },
      bases,
    );
    setMode(start.mode);
    setModeNote(start.note || "");
  }, [basesKnown]);
  const hasVersions = !!listed.length,
    // No version yet: nothing to choose, and nothing to send.
    modeReady = versions.data
      ? !hasVersions || !!mode
      : !ontology.currentVersionId;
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
  const eventsLoaded =
    !!connectors.data && !!sets.data && (eventsPrefill !== null || draftedRead);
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
  // The version built on, and what the sources unticked would drop of it.
  const base =
      mode?.kind === "extend"
        ? bases.find((b) => b.id === mode.baseId)
        : undefined,
    baseVersion = base && read.get(base.id),
    baseDrafted = generations.data?.generations?.find(
      (g) => g.id === baseVersion?.generationId,
    ),
    named = useSources(baseDrafted?.tables);
  const dropped =
    baseVersion && setChoices && connectors.data
      ? droppedSources(
          readAgentBundle(baseVersion.definition),
          baseVersion.documentSetIds || [],
          {
            connectorIds: chosen,
            eventSources: chosenEvents || new Map(),
            setIds: chosenSets || new Set(),
          },
          {
            connectors: (connectors.data.connectors || []).filter(
              (c) => keepSample || !isSampleConnector(c),
            ),
            sets: setChoices,
          },
          (sourceId) => {
            const found = named.byAgentId(sourceId);
            return found?.source === "connector"
              ? found.connectorId
              : undefined;
          },
        )
      : [];
  const currentNumber = listed.find((v) => v.isCurrent)?.version;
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
      const res = await generateOntology(id, o, {
        goal: goal.trim() || undefined,
        ...sources.request,
        ...(hasVersions && mode ? modeRequest(mode) : {}),
      });
      await qc.invalidateQueries({ queryKey: [id, "ontology", o] });
      navigate(paths.generation(o, res.generation!.id));
    } catch (e) {
      setError(e);
      if (e instanceof ApiError && e.status === 409)
        void qc.invalidateQueries({
          queryKey: [id, "ontology", o, "generations"],
        });
    } finally {
      setPending(false);
    }
  };

  const state = sources.state;
  // No <form>: the pickers open the Data area's connection form, a form of
  // its own, whose submit would bubble to this one.
  return (
    <SignInReturn.Provider
      value={{
        path: paths.generate(o),
        picks: {
          // Unknown yet, it is read again on the way back.
          goal: goalText,
          connectorIds: chosen && [...chosen],
          eventSources: chosenEvents && [...chosenEvents],
          setIds: chosenSets && [...chosenSets],
        },
      }}
    >
      <Page width="narrow">
        <PageHeader
          breadcrumbs={crumbs}
          title="Generate an ontology"
          subtitle={
            base
              ? `Foundry’s agent drafts a new version starting from v${base.version} and changes what your goal and sources ask for; check what it changed before you make it current. Your current version stays until you choose otherwise.`
              : "Foundry’s agent reads your synced tables and documents and drafts the types, links and mappings between them. The draft becomes a new version; your current one stays until you choose otherwise."
          }
        />
        <div className="on-stack">
          {hasVersions || (!versions.data && !!ontology.currentVersionId) ? (
            <ModeChoice
              mode={mode}
              setMode={setMode}
              bases={bases}
              known={basesKnown && !!mode}
              failed={
                versions.error
                  ? {
                      what: "this ontology’s versions",
                      error: versions.error,
                      retry: () => void versions.refetch(),
                    }
                  : currentFailed
                    ? {
                        what: `the current version${currentNumber ? ` (v${currentNumber})` : ""} to see whether it can be built on`,
                        error: currentRead!.error,
                        retry: () => void currentRead!.refetch(),
                      }
                    : null
              }
              note={modeNote}
              current={
                ontology.currentVersionId
                  ? {
                      version: currentNumber,
                      refusal: (() => {
                        const v = read.get(ontology.currentVersionId);
                        if (v) return baseRefusal(v);
                        const listedCurrent = listed.find((x) => x.isCurrent);
                        return listedCurrent &&
                          versionFormat(listedCurrent) !== "agent_bundle"
                          ? baseRefusal(listedCurrent)
                          : undefined;
                      })(),
                    }
                  : undefined
              }
            />
          ) : null}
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
            {base && dropped.length > 0 && (
              <Callout
                icon={TriangleAlert}
                title={`Some sources of v${base.version} are unticked`}
                text={droppedText(base.version, dropped)}
              />
            )}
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
            <AiRefusal
              action="Generating an ontology"
              error={error}
              ready={aiReady}
            >
              {!!error && (
                <p className="hf-form-error" role="alert">
                  <SettingsLinked text={sentence((error as Error).message)} />
                </p>
              )}
            </AiRefusal>
            <div className="hf-form-actions">
              <ButtonLink to={paths.ontology(o)}>Cancel</ButtonLink>
              <Button
                variant="primary"
                icon={Sparkles}
                pending={pending}
                disabled={
                  state.kind !== "ready" ||
                  goalChars > MAX_GOAL ||
                  goalText === null ||
                  chosenSets === null ||
                  chosenEvents === null ||
                  !modeReady ||
                  aiReady === false
                }
                onClick={() => void submit()}
              >
                Generate
              </Button>
            </div>
          </div>
        </div>
      </Page>
    </SignInReturn.Provider>
  );
}

/**
 * How the agent drafts: building on a version (a finished agent draft,
 * chosen from `bases`) or starting over from the sources. With nothing to
 * build on, building is off and says why: the current version's refusal,
 * else that no version is a finished draft.
 */
function ModeChoice({
  mode,
  setMode,
  bases,
  known,
  failed,
  note,
  current,
}: {
  mode: GenerateMode | null;
  setMode: (mode: GenerateMode) => void;
  bases: BaseChoice[];
  known: boolean;
  // What couldn't be read, in words after "Couldn't read".
  failed: { what: string; error: unknown; retry: () => void } | null;
  // Why a link's base gave way, if it did.
  note: string;
  // The current version: its number, and why it can't be built on ("" when
  // it can; undefined until known).
  current?: { version?: number; refusal?: string };
}) {
  const textId = useId();
  const base =
    mode?.kind === "extend"
      ? bases.find((b) => b.id === mode.baseId)
      : undefined;
  const currentName = current?.version
    ? `v${current.version}`
    : "The current version";
  // Why the current version isn't the default base, when it isn't.
  const currentWhy = current?.refusal
    ? `${currentName} can’t be built on: ${current.refusal}.`
    : "";
  return (
    <Section
      id="on-mode"
      title="How to draft"
      description="Build on a version to start from what it has, or start over from your sources."
    >
      {failed ? (
        <p className="hf-form-error" role="alert">
          Couldn’t read {failed.what}:{" "}
          {sentence((failed.error as Error).message)}{" "}
          <Button size="sm" onClick={failed.retry}>
            Retry
          </Button>
        </p>
      ) : !known ? (
        <SkeletonText lines={3} />
      ) : (
        <fieldset className="plain-fieldset" aria-describedby={textId}>
          <legend className="hf-sr-only">How the agent drafts</legend>
          <div className="choice-options provider-options">
            <ChoiceCard
              name="generate-mode"
              title="Build on a version"
              description={
                bases.length
                  ? "Start from its types, links, mappings, document routes and rules, and change what your goal and sources ask for."
                  : `${currentWhy || "No version is a finished agent draft."} Only a finished agent draft can be built on.`
              }
              icon={<Layers size={20} />}
              checked={mode?.kind === "extend"}
              disabled={!bases.length}
              onChange={() => {
                const pick = bases.find((b) => b.current) || bases[0];
                if (pick) setMode({ kind: "extend", baseId: pick.id });
              }}
            />
            <ChoiceCard
              name="generate-mode"
              title="Start over from the sources"
              description="Draft every type, link and mapping again from your sources and goal, keeping nothing of earlier versions."
              icon={<RotateCcw size={20} />}
              checked={mode?.kind === "scratch"}
              onChange={() => setMode({ kind: "scratch" })}
            />
          </div>
          {mode?.kind === "extend" && (
            <label className="hf-field on-base-field">
              Version to build on
              <Select
                label="Version to build on"
                value={mode.baseId}
                onChange={(baseId) => setMode({ kind: "extend", baseId })}
                options={bases.map((b) => ({ value: b.id, label: b.label }))}
              />
            </label>
          )}
          <p id={textId} className="on-muted on-mode-text" aria-live="polite">
            {mode ? modeText(mode, base, current?.version) : ""}
          </p>
          {note && <p className="on-muted">{note}</p>}
          {!note && bases.length > 0 && currentWhy && (
            <p className="on-muted">
              {currentWhy} Choose another version to build on, or start over.
            </p>
          )}
        </fieldset>
      )}
    </Section>
  );
}
