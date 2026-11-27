// Decisions area: what an ontology's findings runs published (insights,
// changes, decisions, leads and emerging patterns), each with a proof of
// recorded, replayable reads, lazy-loaded by main.tsx's route table under
// /decisions, inside the ontology's scope. /decisions opens the ontology last
// opened; its page lists the tab's findings (Decisions, Data health or
// Leads, `?tab=`), and a finding opens under it by its fingerprint.
import "./decisions.css";
import { lazy, Suspense, type ComponentType } from "react";
import { Route, Routes, useNavigate, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Scale } from "lucide-react";
import {
  EmptyState,
  Page,
  PageHeader,
  Tabs,
  SkeletonText,
  plural,
} from "../../kit";
import { NotFound } from "../../shell/ErrorBoundary";
import { ApiError } from "../../api";
import { useWorkspace } from "../../ui";
import { Callout } from "../ontology/parts";
import { OpenOntology } from "../ontology/ontologies";
import {
  LoadNotice,
  LoadPicker,
  useLoadSelection,
} from "../ontology/load-selection";
import {
  OntologyPicker,
  OntologyScope,
  ontologyName,
  useOntology,
} from "../ontology/scope";
import { findingQueries, FindingsParseError, goalQueries } from "./api";
import { FindingList } from "./list";
import { LeadsHeader } from "./leads";
import {
  ALL_STATUSES,
  EMPTY_TEXT,
  FINDING_TABS,
  OPEN_STATUSES,
  TAB_LABELS,
  emptiness,
  failureText,
  runNote,
  tabCounts,
  tabOf,
} from "./model";
import { decisionsPaths as paths } from "./paths";

const FindingPage = lazy(() =>
  import("./finding").then((m) => ({ default: m.FindingPage })),
);

/**
 * The goals panel of site-goals' goals.tsx (CRUD, the metric builder, hunts):
 * it takes the page's ontology and reads the rest itself. Plugged in when
 * that file lands.
 */
export type GoalsPanelProps = { ontologyId: string };
const GoalsPanel: ComponentType<GoalsPanelProps> | null = null;

export function DecisionsRoutes() {
  return (
    <Routes>
      <Route
        index
        element={
          <OpenOntology
            title="Decisions"
            to={(o) => paths.ontologyDecisions(o)}
            reads
          />
        }
      />
      <Route path=":ontologyId" element={<OntologyScope />}>
        <Route index element={<DecisionsPage />} />
        <Route
          path=":fingerprint"
          element={
            <Suspense
              fallback={
                <Page>
                  <SkeletonText lines={6} />
                </Page>
              }
            >
              <FindingPage />
            </Suspense>
          }
        />
        <Route path="*" element={<NotFound />} />
      </Route>
      <Route path="*" element={<NotFound />} />
    </Routes>
  );
}

function DecisionsPage() {
  const { id: ws, grantee } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    navigate = useNavigate();
  const [params] = useSearchParams();
  const tab = tabOf(params.get("tab")),
    goalId = params.get("goal") || undefined,
    dismissed = params.get("dismissed") === "1";
  const selection = useLoadSelection();
  const list = useQuery({
    ...findingQueries.list(ws, o, {
      tab,
      goalId,
      status: dismissed ? ALL_STATUSES : OPEN_STATUSES,
    }),
    // A run in progress is read again until it publishes.
    refetchInterval: (q: {
      state: { data?: { latestRun?: { status: string } } };
    }) => (q.state.data?.latestRun?.status === "running" ? 15_000 : false),
  });
  const summary = useQuery(findingQueries.summary(ws));
  const goals = useQuery(goalQueries.list(ws, o));
  // A grantee never reads the switches (they carry spend).
  const settings = useQuery({
    ...findingQueries.settings(ws),
    enabled: !grantee,
  });
  const mine = summary.data?.find((s) => s.ontologyId === o);
  const view = { tab, goalId, dismissed };
  const goalNames = new Map((goals.data ?? []).map((g) => [g.id, g.text]));
  const hasLoad = !!ontology.currentLoad;
  const data = list.data;
  const empty = emptiness({
    enabled: data?.enabled ?? true,
    hasLoad,
    run: data?.latestRun,
    shown: data?.findings.length ?? 0,
    elsewhere: (mine?.counts ?? []).some((c) => c.open > 0),
  });
  const notes = data
    ? runNote(
        data.latestRun,
        settings.data?.agentAvailable,
        settings.data?.agentUnavailableReason,
      ).filter((n) => n.id !== "agent" || data.enabled)
    : [];
  return (
    <Page>
      <PageHeader
        title="Decisions"
        subtitle={`What ${ontologyName(ontology)}’s data says is worth deciding, each with the reads it rests on.`}
        actions={
          <>
            <OntologyPicker
              ontologyId={o}
              to={(id) => paths.ontologyDecisions(id)}
            />
            <LoadPicker selection={selection} />
          </>
        }
        tabs={
          <Tabs
            label="Decisions"
            idPrefix="decisions"
            value={tab}
            onChange={(id) =>
              navigate(
                paths.ontologyDecisions(o, { tab: tabOf(id), dismissed }),
              )
            }
            items={FINDING_TABS.map((t) => ({
              id: t,
              label: TAB_LABELS[t],
              count: tabCounts(mine, t).open || undefined,
            }))}
          />
        }
      />
      <LoadNotice selection={selection} />
      {GoalsPanel && tab !== "health" && <GoalsPanel ontologyId={o} />}
      {tab === "leads" && (
        <LeadsHeader
          ontologyId={o}
          goals={goals.data ?? []}
          goalId={goalId}
          onGoal={(id) =>
            navigate(
              paths.ontologyDecisions(o, {
                tab: "leads",
                goalId: id || undefined,
                dismissed,
              }),
            )
          }
        />
      )}
      {notes.length > 0 && (
        <div className="dd-notes-top">
          {notes.map((n) => (
            <Callout
              key={n.id}
              icon={Scale}
              tone={n.id === "failed" ? "danger" : "muted"}
              title={n.text}
            />
          ))}
        </div>
      )}
      {list.isPending ? (
        <SkeletonText lines={6} />
      ) : !data ? (
        <EmptyState
          icon={Scale}
          title={
            list.error instanceof FindingsParseError
              ? "Couldn’t read the findings"
              : list.error instanceof ApiError && list.error.status === 404
                ? "No findings here"
                : "Couldn’t load the findings"
          }
          text={
            list.error instanceof FindingsParseError
              ? failureText(list.error.failure)
              : list.error?.message
          }
        />
      ) : empty ? (
        <EmptyState
          icon={Scale}
          title={EMPTY_TEXT[empty.kind].title}
          text={EMPTY_TEXT[empty.kind].text}
        />
      ) : (
        <>
          <p className="on-muted dd-count">
            {plural(data.findings.length, "finding")}
          </p>
          <FindingList
            findings={data.findings}
            ontologyId={o}
            view={view}
            goals={goalNames}
          />
        </>
      )}
    </Page>
  );
}
