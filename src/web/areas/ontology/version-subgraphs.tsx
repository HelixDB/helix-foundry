import { useState } from "react";
import { useSearchParams } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import {
  ArrowRight,
  Boxes,
  CornerDownRight,
  DatabaseZap,
  Split,
  TriangleAlert,
} from "lucide-react";
import type { OntologyGeneration, OntologyVersion } from "../../../shared/wfe";
import { trackEvent } from "../../analytics";
import { capitalised, sentence } from "../../api";
import {
  Button,
  ButtonLink,
  DataGrid,
  EmptyState,
  Section,
  Tag,
} from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { loadVersion, type AgentBundle } from "./model";
import { Callout } from "./parts";
import { setCurrentVersion } from "./queries";
import { useOntology } from "./scope";
import type { Sources } from "./sources";
import { SplitEditor } from "./split-editor";
import {
  applyOffer,
  readLoadMove,
  type PlanDraft,
  type SplitRun,
} from "./split-model";

// A version's Subgraphs tab: the subgraphs it declares, with what each
// holds, uses and exports, and its bridges (the links whose ends sit in two
// subgraphs). A row opens the version's types read through that subgraph,
// and its Ask about it asks about that subgraph (paths.ask's `subgraph`).
// A whole version that can be split says so. Where the version can be split
// now, by this viewer, it opens the split editor (`?split=edit`). A current
// split version whose load is still read at another version says so, and
// offers to apply it to that load when it is that version's own split.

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
  const { id: o } = useOntology();
  const { layout } = bundle;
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
      <DataGrid
        label="Subgraphs"
        rows={layout.subgraphs.map((s) => ({
          ...s,
          types: homed(homes.types, s.name).length,
          links: homed(homes.links, s.name).length,
          bridges: bridgesOf(s.name).length,
        }))}
        getRowKey={(r) => r.name}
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
            width: 130,
            render: (r) => <span className="hf-mono">{r.name}</span>,
          },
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
            width: 130,
            sortable: false,
            // Asks about the subgraph: the Analyst's page asks only it
            // (`subgraph`) in a new thread (`new`, so a phone opens its
            // composer, not the thread list), Founder's starts a chat about
            // it (`about`). The name keeps the visible text.
            render: (r) => (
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
                onClick={(e) => e.stopPropagation()}
                onKeyDown={(e) => e.stopPropagation()}
              >
                Ask about it
              </ButtonLink>
            ),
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
    </div>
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
