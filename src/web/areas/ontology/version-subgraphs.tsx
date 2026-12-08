import { useSearchParams } from "react-router-dom";
import { ArrowRight, Boxes, TriangleAlert } from "lucide-react";
import { DataGrid, EmptyState, Section, Tag } from "../../kit";
import type { AgentBundle } from "./model";

// A version's Subgraphs tab: the subgraphs it declares, with what each
// holds, uses and exports, and its bridges (the links whose ends sit in two
// subgraphs). A row opens the version's types read through that subgraph.
// A whole version that can be split says so.

/** The names of `homes`' entries homed in `subgraph`. */
const homed = (homes: ReadonlyMap<string, string | null>, subgraph: string) =>
  [...homes].filter(([, home]) => home === subgraph).map(([name]) => name);

export function VersionSubgraphs({
  bundle,
  canSplit,
}: {
  bundle: AgentBundle;
  // Whether the viewer may split the version: an owner or admin.
  canSplit: boolean;
}) {
  const [, setParams] = useSearchParams();
  const { layout } = bundle;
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
        onRowClick={(r) =>
          setParams((p) => {
            const next = new URLSearchParams(p);
            next.set("subgraph", r.name);
            next.set("tab", "types");
            return next;
          })
        }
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
