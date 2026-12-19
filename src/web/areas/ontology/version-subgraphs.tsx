import "./plan.css";
import "./subgraphs.css";
import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowRight,
  Boxes,
  CornerDownRight,
  DatabaseZap,
  PenLine,
  RotateCcw,
  ShieldCheck,
  Split,
  TriangleAlert,
} from "lucide-react";
import { SELF_HOSTED } from "../../../shared/deployment";
import type {
  FoundryOntologyLivePlan,
  OntologyGeneration,
  OntologyVersion,
  OntologyVersionSubgraph,
} from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { capitalised, sentence } from "../../api";
import {
  Button,
  ButtonLink,
  DataGrid,
  EmptyState,
  Section,
  Tag,
  formatDate,
  formatRelative,
} from "../../kit";
import { paths } from "../../paths";
import { canManage, useWorkspace } from "../../ui";
import { AiGate, useAiConfigured } from "../workspace/ai-gate";
import { loadOffered } from "./loads";
import { loadVersion, type AgentBundle } from "./model";
import { Callout } from "./parts";
import { PlanLiveNote } from "./plan-live";
import { newestVersion } from "./plan-forms";
import {
  SUBGRAPH_STATUS_WORDS,
  subgraphHue,
  subgraphStatus,
  type SubgraphStatus,
} from "./plan-model";
import {
  ontologyQueries,
  planQueries,
  setCurrentVersion,
  verifyOntologySubgraph,
} from "./queries";
import { useOntology } from "./scope";
import type { Sources } from "./sources";
import { SplitEditor } from "./split-editor";
import {
  applyOffer,
  readLoadMove,
  type PlanDraft,
  type SplitRun,
} from "./split-model";
import { SubgraphPlanDialog } from "./subgraph-plan";
import { useSampleOntology } from "./use-sample-ontology";

// A version's Subgraphs tab: the subgraphs it declares, with what each
// holds, uses and exports, and its bridges (the links whose ends sit in two
// subgraphs). A row opens the version's types read through that subgraph,
// and its Ask about it asks about that subgraph (paths.ask's `subgraph`).
// Where the deployment drafts subgraphs (`subgraphPlans`), each says its
// status (plan-model's subgraphStatus: drafted, verified or changed since,
// with who and when, by its digest); an owner or admin marks one verified
// at the digest read, and, on the ontology's newest version, redrafts one
// (Add and Redraft's form, ./subgraph-plan.tsx, in a dialog). A subgraph
// without a digest (a version from before digests) can't be verified until
// a new version is made. `?subgraph=` (a plan's Review it) marks its row.
// A whole version that can be split says so. Where the version can be split
// now, by this viewer, it opens the split editor (`?split=edit`). A current
// split version whose load is still read at another version says so, and
// offers to apply it to that load when it is that version's own split.
// When the current load carries its subgraphs and is at this version (or
// can be moved to it in place), owners and admins reload a subgraph of it
// from its row: the overview's Load dialog, on Reload subgraphs. Hosted,
// owners and admins are pointed to Settings › Access, which grants one.

/**
 * What the split editor works on, kept by the version page so it outlives
 * the tab: the draft, and the Check or Create it started.
 */
export type SplitState = {
  sources: Sources;
  draft: PlanDraft | null;
  setDraft: (draft: PlanDraft | null) => void;
  run: SplitRun | null;
  setRun: (run: SplitRun | null) => void;
  // Edits are pending on the Edit tab.
  editsStaged: boolean;
};

/** The names of `homes`' entries homed in `subgraph`. */
const homed = (homes: ReadonlyMap<string, string | null>, subgraph: string) =>
  [...homes].filter(([, home]) => home === subgraph).map(([name]) => name);

export function VersionSubgraphs({
  bundle,
  version,
  generation,
  canSplit,
  split,
}: {
  bundle: AgentBundle;
  version: OntologyVersion;
  // The generation that made the version, once read.
  generation?: OntologyGeneration | null;
  // Whether the viewer may split versions: an owner or admin.
  canSplit: boolean;
  // The editor's state, where this version can be split now by this viewer.
  split?: SplitState;
}) {
  const [params, setParams] = useSearchParams();
  const { id: ws, notify, role } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    qc = useQueryClient();
  const { layout } = bundle;
  // Statuses and their actions show while the deployment drafts subgraphs.
  const plans = !!useQuery(ontologyQueries.list(ws)).data?.subgraphPlans;
  const versions = useQuery({
    ...ontologyQueries.versions(ws, o),
    enabled: plans && canSplit,
  });
  // Redraft makes a plan over the newest version only.
  const newest =
    versions.data && newestVersion(versions.data.versions || [])?.id;
  const [verifying, setVerifying] = useState(""),
    [redrafting, setRedrafting] = useState<string | null>(null);
  // The current load, when it carries its subgraphs and is at this version
  // or can be moved to it in place: owners and admins reload a subgraph of
  // it from its row (the overview's Load dialog, `?reload=`).
  const loads = useQuery({
    ...ontologyQueries.loads(ws, o),
    enabled: canManage(role) && layout.kind === "split",
  });
  const currentLoad = loads.data?.loads?.find((l) => l.current);
  // Reload opens the overview's Load dialog of the ontology's current
  // version, offered only while that version can be loaded.
  const currentId = ontology.currentVersionId || "";
  const current = useQuery({
    ...ontologyQueries.version(ws, o, currentId),
    enabled: !!currentLoad?.subgraphs?.length && !!currentId,
  }).data?.version;
  const reloadable = new Set(
    canManage(role) &&
    currentLoad &&
    loadOffered(currentId === version.id ? version : current) &&
    (currentLoad.versionId === version.id ||
      currentLoad.remapVersionId === version.id)
      ? (currentLoad.subgraphs || []).map((s) => s.name)
      : [],
  );
  const declared = new Map(
    (version.subgraphs || []).map((s): [string, OntologyVersionSubgraph] => [
      s.name,
      s,
    ]),
  );
  const verify = async (s: OntologyVersionSubgraph) => {
    setVerifying(s.name);
    try {
      await verifyOntologySubgraph(ws, o, version.id, s.name, s.digest || "");
      notify(`${s.name} is verified.`);
    } catch (e) {
      notify(capitalised((e as Error).message), true);
    } finally {
      setVerifying("");
      // Every version with its digest reads verified now, and those of its
      // name with another changed.
      await qc.invalidateQueries({ queryKey: [ws, "ontology", o] });
    }
  };
  const edit = (open: boolean) => {
    if (open)
      trackEvent("split_opened", {
        from: layout.kind === "whole" ? "whole" : "split",
      });
    setParams((p) => {
      const next = new URLSearchParams(p);
      if (open) next.set("split", "edit");
      else next.delete("split");
      return next;
    });
  };
  if (split && params.get("split") === "edit")
    return (
      <SplitEditor
        bundle={bundle}
        version={version}
        {...split}
        onClose={() => edit(false)}
      />
    );
  if (layout.kind === "whole")
    return (
      <EmptyState
        icon={Boxes}
        title="One ontology, no subgraphs"
        text={
          canSplit
            ? "Split this version into subgraphs to read its types, links and data in groups. Nothing it defines changes."
            : "An owner or admin can split this version into subgraphs."
        }
        action={
          split && (
            <Button variant="primary" icon={Split} onClick={() => edit(true)}>
              Split into subgraphs
            </Button>
          )
        }
      />
    );
  const { homes, bridges } = layout;
  const links = bundle.ontology.ok ? bundle.ontology.value.links : [];
  const ends = new Map(links.map((l) => [l.name, l]));
  // A bridge touches the subgraphs of both its ends.
  const bridgesOf = (subgraph: string) =>
    bridges.filter((b) => {
      const l = ends.get(b);
      return (
        homes.types.get(l?.from || "") === subgraph ||
        homes.types.get(l?.to || "") === subgraph
      );
    });
  // What a split that breaks the grammar leaves without a home. A stored
  // version passed the engine's checks, so this should never show.
  const unhomed = bundle.ontology.ok
    ? [
        ...bundle.ontology.value.types
          .filter((t) => !homes.types.has(t.name))
          .map((t) => t.name),
        ...links.filter((l) => !homes.links.has(l.name)).map((l) => l.name),
        ...bundle.ontology.value.relations
          .filter((r) => !homes.relations.has(r.name))
          .map((r) => r.name),
        ...bundle.ontology.value.rules
          .filter((r) => !homes.rules.has(r.name))
          .map((r) => r.name),
        ...bundle.ontology.value.constraints
          .filter((c) => !homes.constraints.has(c.name))
          .map((c) => c.name),
      ]
    : [];
  const names = layout.subgraphs.map((s) => s.name);
  const statusOf = (name: string): SubgraphStatus =>
    subgraphStatus(declared.get(name) ?? { name });
  const undigested =
    plans && layout.subgraphs.some((s) => !declared.get(s.name)?.digest);
  const redraftable = plans && canSplit && newest === version.id;
  return (
    <div className="on-stack">
      <LoadBehind
        version={version}
        generation={generation}
        canApply={canSplit}
      />
      {split && (
        <div className="hf-form-actions on-split-open">
          <Button icon={Split} onClick={() => edit(true)}>
            Edit split
          </Button>
        </div>
      )}
      {layout.problems[0] && (
        <div className="on-card is-danger" role="alert">
          <span className="on-card-icon" aria-hidden>
            <TriangleAlert size={16} />
          </span>
          <div className="on-card-text">
            <strong>This version’s subgraphs don’t add up</strong>
            <p>
              {layout.problems[0].message}.
              {layout.problems.length > 1 &&
                ` And ${layout.problems.length - 1} more.`}
            </p>
          </div>
        </div>
      )}
      {undigested && (
        <p className="on-muted" role="note">
          Create a new version to verify its subgraphs.
        </p>
      )}
      {/* Settings › Access is hosted, and owners' and admins'. */}
      {!SELF_HOSTED && canManage(role) && (
        <p className="on-muted">
          <Link to={paths.settings("access")}>
            Grant a subgraph in Settings › Access.
          </Link>
        </p>
      )}
      <DataGrid
        label="Subgraphs"
        rows={layout.subgraphs.map((s) => ({
          ...s,
          types: homed(homes.types, s.name).length,
          links: homed(homes.links, s.name).length,
          bridges: bridgesOf(s.name).length,
          status: statusOf(s.name),
        }))}
        getRowKey={(r) => r.name}
        selectedKey={params.get("subgraph") ?? undefined}
        rowHeight={44}
        maxHeight={640}
        emptyText="This version declares no subgraphs."
        onRowClick={(r) => {
          trackEvent("subgraph_opened", { from: "tab" });
          setParams((p) => {
            const next = new URLSearchParams(p);
            next.set("subgraph", r.name);
            next.set("tab", "types");
            return next;
          });
        }}
        columns={[
          {
            key: "name",
            label: "Name",
            width: 150,
            render: (r) => (
              <span className="on-subgraph-name">
                <span
                  className="on-plan-hue"
                  aria-hidden
                  style={{ background: subgraphHue(names, r.name) }}
                />
                <span className="hf-mono">{r.name}</span>
              </span>
            ),
          },
          ...(plans
            ? [
                {
                  key: "status",
                  label: "Status",
                  type: "string",
                  width: 200,
                  sortValue: (r: { status: SubgraphStatus }) =>
                    SUBGRAPH_STATUS_WORDS[r.status.state],
                  render: (r: { status: SubgraphStatus }) => (
                    <SubgraphStatusCell status={r.status} />
                  ),
                },
              ]
            : []),
          {
            key: "description",
            label: "Description",
            width: 280,
            render: (r) => (
              <span className="on-cell-text" title={r.description}>
                {r.description}
              </span>
            ),
          },
          { key: "types", label: "Types", width: 80, type: "integer" },
          { key: "links", label: "Links", width: 80, type: "integer" },
          { key: "bridges", label: "Bridges", width: 90, type: "integer" },
          {
            key: "uses",
            label: "Uses",
            type: "string",
            width: 130,
            sortValue: (r) => r.uses.join(", "),
            render: (r) => (
              <span className="on-cell-text" title={r.uses.join(", ")}>
                {r.uses.join(", ") || "—"}
              </span>
            ),
          },
          {
            key: "exports",
            label: "Exports",
            type: "string",
            width: 180,
            sortValue: (r) => r.exports.join(", "),
            render: (r) => (
              <span className="on-cell-text" title={r.exports.join(", ")}>
                {r.exports.join(", ") || "—"}
              </span>
            ),
          },
          {
            key: "ask",
            label: <span className="hf-sr-only">Ask</span>,
            // No type icon: the column holds buttons, not values.
            className: "on-actions",
            sortable: false,
            // Asks about the subgraph: the Analyst's page asks only it
            // (`subgraph`) in a new thread (`new`, so a phone opens its
            // composer, not the thread list), Founder's starts a chat about
            // it (`about`). The name keeps the visible text.
            width:
              130 + (plans && canSplit ? 230 : 0) + (reloadable.size ? 100 : 0),
            render: (r) => {
              const s = declared.get(r.name);
              const verifiable =
                plans &&
                canSplit &&
                !!s?.digest &&
                r.status.state !== "verified";
              // Its buttons don't open the row.
              const stop = {
                onClick: (e: { stopPropagation: () => void }) =>
                  e.stopPropagation(),
                onKeyDown: (e: { stopPropagation: () => void }) =>
                  e.stopPropagation(),
              };
              return (
                <span className="on-subgraph-actions">
                  <ButtonLink
                    size="sm"
                    variant="ghost"
                    icon={CornerDownRight}
                    aria-label={`Ask about it: ${r.name}`}
                    to={paths.ask(o, {
                      subgraph: r.name,
                      about: `the ${r.name} subgraph`,
                      new: true,
                    })}
                    {...stop}
                  >
                    Ask about it
                  </ButtonLink>
                  {verifiable && (
                    <span {...stop}>
                      <Button
                        size="sm"
                        variant="ghost"
                        icon={ShieldCheck}
                        aria-label={`Mark verified: ${r.name}`}
                        pending={verifying === r.name}
                        disabled={!!verifying && verifying !== r.name}
                        onClick={() => void verify(s)}
                      >
                        Mark verified
                      </Button>
                    </span>
                  )}
                  {redraftable && (
                    <span {...stop}>
                      <Button
                        size="sm"
                        variant="ghost"
                        icon={PenLine}
                        aria-label={`Redraft: ${r.name}`}
                        onClick={() => setRedrafting(r.name)}
                      >
                        Redraft
                      </Button>
                    </span>
                  )}
                  {reloadable.has(r.name) && (
                    <ButtonLink
                      size="sm"
                      variant="ghost"
                      icon={RotateCcw}
                      aria-label={`Reload: ${r.name}`}
                      to={paths.reloadSubgraph(o, r.name)}
                      {...stop}
                    >
                      Reload
                    </ButtonLink>
                  )}
                </span>
              );
            },
          },
        ]}
      />
      <Section
        id="on-bridges"
        title="Bridges"
        description="Links whose ends sit in two subgraphs. Each lives in the subgraph that uses the other."
      >
        <DataGrid
          label="Bridges"
          rows={bridges.map((name) => {
            const l = ends.get(name);
            return {
              name,
              from: l?.from || "",
              to: l?.to || "",
              fromHome: homes.types.get(l?.from || "") || "",
              toHome: homes.types.get(l?.to || "") || "",
              home: homes.links.get(name) || "",
            };
          })}
          getRowKey={(r) => r.name}
          rowHeight={44}
          maxHeight={480}
          emptyText="No link joins two subgraphs."
          columns={[
            {
              key: "name",
              label: "Link",
              width: 200,
              render: (r) => <span className="hf-mono">{r.name}</span>,
            },
            {
              key: "from",
              label: "From",
              width: 220,
              render: (r) => (
                <span className="on-endpoints">
                  {r.from} <Tag>{r.fromHome}</Tag>
                </span>
              ),
            },
            {
              key: "to",
              label: "To",
              width: 240,
              render: (r) => (
                <span className="on-endpoints">
                  <ArrowRight size={12} aria-label="to" /> {r.to}{" "}
                  <Tag>{r.toHome}</Tag>
                </span>
              ),
            },
            {
              key: "home",
              label: "Home",
              width: 150,
              render: (r) => <span className="hf-mono">{r.home}</span>,
            },
          ]}
        />
      </Section>
      {unhomed.length > 0 && (
        <Section id="on-unhomed" title="Not in a subgraph">
          <p className="on-muted hf-mono">{unhomed.join(", ")}</p>
        </Section>
      )}
      {redrafting !== null && (
        <RedraftDialog
          version={version}
          subgraph={redrafting}
          startingGoal={generation?.goal?.trim() || ""}
          livePlan={ontology.livePlan}
          onClose={() => setRedrafting(null)}
        />
      )}
    </div>
  );
}

/** A subgraph's status, with who verified it and when. */
function SubgraphStatusCell({ status }: { status: SubgraphStatus }) {
  const words = SUBGRAPH_STATUS_WORDS[status.state];
  if (!("byName" in status)) return <span className="on-muted">{words}</span>;
  const who = [status.byName, status.at && formatRelative(status.at)]
    .filter(Boolean)
    .join(", ");
  return (
    <span className="on-subgraph-status">
      <Tag tone={status.state === "verified" ? "success" : "warning"}>
        {words}
      </Tag>
      {who && <small title={who}>{who}</small>}
    </span>
  );
}

/**
 * Redraft a subgraph of the newest version: Add and Redraft's form in a
 * dialog, which leaves for the plan page once the plan is made. While a
 * plan runs or holds, or (locally) no AI provider is chosen, it says why
 * nothing can be planned; a proposed plan it replaces is said first.
 */
function RedraftDialog({
  version,
  subgraph,
  startingGoal,
  livePlan,
  onClose,
}: {
  version: OntologyVersion;
  subgraph: string;
  startingGoal: string;
  livePlan: FoundryOntologyLivePlan | null | undefined;
  onClose: () => void;
}) {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology(),
    sample = useSampleOntology(),
    aiReady = useAiConfigured();
  const proposed = useQuery({
    ...planQueries.plan(ws, o, livePlan?.id || ""),
    enabled: livePlan?.state === "proposed",
  }).data?.plan;
  const runs = livePlan?.state === "running" || livePlan?.state === "holding";
  return (
    <SubgraphPlanDialog
      kind="redraft"
      version={version}
      subgraph={subgraph}
      startingGoal={startingGoal}
      keepSample={sample?.id === o}
      replacing={
        livePlan?.state === "proposed" && proposed?.createdAt
          ? formatDate(proposed.createdAt)
          : null
      }
      blocked={
        (runs && livePlan && <PlanLiveNote plan={livePlan} />) ||
        (aiReady === false && <AiGate action="Drafting subgraphs" />) ||
        undefined
      }
      onClose={onClose}
    />
  );
}

/**
 * On a current split version whose load is read at another version: which
 * one, and the way to read the load by subgraph. A split of that very
 * version is applied to the load in place (making it current again moves the
 * load, with nothing loaded); anything else is loaded, with the header's
 * Load. An apply the WFE keeps the load for says why, and asks for a load.
 */
function LoadBehind({
  version,
  generation,
  canApply,
}: {
  version: OntologyVersion;
  generation?: OntologyGeneration | null;
  // Whether the viewer may make versions current: an owner or admin.
  canApply: boolean;
}) {
  const { id: ws, notify } = useWorkspace(),
    { id: o, ontology } = useOntology(),
    qc = useQueryClient();
  const [pending, setPending] = useState(false),
    [kept, setKept] = useState("");
  const offer = applyOffer(
    { id: version.id, isCurrent: ontology.currentVersionId === version.id },
    generation,
    ontology.currentLoad,
  );
  if (offer === "none") return null;
  const apply = async () => {
    setPending(true);
    try {
      const made = await setCurrentVersion(ws, o, {
        versionId: version.id,
        expectedCurrentVersionId: version.id,
      });
      const move = readLoadMove(made.loadMove);
      if (move.kind === "kept")
        setKept(
          move.message || `the load was kept: load version ${version.version}`,
        );
      else notify("Applied to the current load.");
    } catch (e) {
      notify(capitalised((e as Error).message), true);
    } finally {
      setPending(false);
      await qc.invalidateQueries({ queryKey: [ws, "ontology", o] });
    }
  };
  const applies = offer === "apply" && !kept;
  return (
    <Callout
      icon={DatabaseZap}
      tone="muted"
      title={`The current load reads version ${loadVersion(ontology.currentLoad || {}).replace(/^v/, "")}`}
      text={
        kept
          ? sentence(kept)
          : applies
            ? `Version ${version.version} differs from it in its subgraphs only: apply it to read the load by subgraph. Nothing is loaded again.`
            : `Load version ${version.version} to read it by subgraph.`
      }
      action={
        applies &&
        canApply && (
          <Button size="sm" pending={pending} onClick={() => void apply()}>
            Apply to the current load
          </Button>
        )
      }
    />
  );
}
