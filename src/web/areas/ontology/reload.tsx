import "./plan.css";
import "./subgraphs.css";
import { useEffect, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { RotateCcw, TriangleAlert } from "lucide-react";
import type {
  FoundryDocumentSet,
  FoundryLoad,
  FoundryLoadSubgraph,
  OntologyVersion,
} from "../../../shared/wfe";
import { errorText } from "../../api";
import {
  Button,
  DataGrid,
  Section,
  SkeletonText,
  StatusBadge,
  formatDate,
  formatRelative,
} from "../../kit";
import { liveRead } from "../documents/model";
import { versionFormat } from "./format";
import {
  LOAD_LIMITS,
  readAgentBundle,
  scopeNames,
  type AgentBundle,
} from "./model";
import { Callout } from "./parts";
import { subgraphHue } from "./plan-model";
import { ontologyQueries } from "./queries";
import {
  notConfinedText,
  reloadChoices,
  reloadCostText,
  reloadEnabled,
  rereadSetIds,
  rereadText,
  rowNote,
  selectionProblem,
  subgraphStatusText,
  tablesBehindText,
  tickedParts,
  type ReloadChoices,
} from "./reload-model";
import { useOntology } from "./scope";
import type { Layout } from "./subgraphs";
import { useWorkspace } from "../../ui";

// Reloading some subgraphs of the current load, on screen: the current
// load's subgraphs as a table (the overview's Data loads and the current
// load's page), and the Load dialog's Reload subgraphs (its checklist and
// what it re-reads). What to offer and say is ./reload-model.ts's; the
// server's checks and words stay the judge.

/** Words with `code` spans (names, as the server writes them) set apart. */
export function Ticked({ text }: { text: string }) {
  return (
    <>
      {tickedParts(text).map((p, i) =>
        "code" in p ? (
          <code key={i}>{p.code}</code>
        ) : (
          <span key={i}>{p.text}</span>
        ),
      )}
    </>
  );
}

/** A version's bundle, when it is an agent draft. */
const bundleOf = (v: OntologyVersion | null | undefined) =>
  v && versionFormat(v) === "agent_bundle"
    ? readAgentBundle(v.definition)
    : undefined;

/**
 * The current load's subgraphs (`load.subgraphs`, which only the current
 * load of a version with subgraphs carries): where each stands, when it was
 * last written, its tables and how many a sync changed since, the
 * documents it waits for, the subgraphs it shares a table with, and, for
 * owners and admins (`onReload`), its Reload, disabled with why (also while
 * `offersLoad` is false: the ontology's current version can't be loaded, so
 * its Load dialog, where Reload opens, isn't offered). `layout`,
 * the load's version's, orders the rows and names what each uses;
 * `currentVersion`, the ontology's, says when a reload stays at the load's
 * own version.
 */
export function SubgraphsSection({
  load,
  loads,
  layout,
  currentVersion,
  offersLoad,
  onReload,
}: {
  load: FoundryLoad;
  loads: readonly FoundryLoad[];
  layout: Layout;
  currentVersion?: OntologyVersion | null;
  offersLoad: boolean;
  onReload?: (name: string) => void;
}) {
  const { ontology } = useOntology();
  const live = liveRead(loads);
  const order =
    layout.kind === "split" ? layout.subgraphs.map((s) => s.name) : [];
  const rank = (name: string) => {
    const at = order.indexOf(name);
    return at < 0 ? order.length : at;
  };
  const rows = [...(load.subgraphs || [])].sort(
    (a, b) => rank(a.name) - rank(b.name) || (a.name < b.name ? -1 : 1),
  );
  const names = rows.map((r) => r.name);
  const usesOf = (name: string) =>
    layout.kind === "split"
      ? (layout.subgraphs.find((s) => s.name === name)?.uses ?? [])
      : [];
  const note = rowNote(load, currentVersion || undefined);
  // A member who can't read the ontology's database can't reload it.
  const hidden = !ontology.tenantId;
  return (
    <Section
      id="on-load-subgraphs"
      title="Subgraphs of the current load"
      description={
        <>
          Where each subgraph of the current load stands. Reloading one brings
          the tables its mappings read up to their newest data in place, then
          reads the documents it waits for; the others stay as loaded.
          {note && ` ${note}`}
        </>
      }
    >
      <DataGrid<FoundryLoadSubgraph & { statusText: string }>
        label="Subgraphs of the current load"
        rows={rows.map((r) => ({
          ...r,
          statusText: subgraphStatusText(r, loads, usesOf(r.name)).text,
        }))}
        getRowKey={(r) => r.name}
        rowHeight={56}
        maxHeight={480}
        columns={[
          {
            key: "name",
            label: "Subgraph",
            width: 140,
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
          {
            key: "statusText",
            label: "Status",
            width: 200,
            render: (r) => {
              const s = subgraphStatusText(r, loads, usesOf(r.name));
              return (
                <span className="on-reload-status">
                  <StatusBadge status={s.status} label={s.text} size="sm" />
                  {s.notes.map((n) => (
                    <small key={n} className="on-muted on-cell-text" title={n}>
                      <Ticked text={n} />
                    </small>
                  ))}
                </span>
              );
            },
          },
          {
            key: "loadedAt",
            label: "Last loaded",
            width: 120,
            type: "timestamp",
            render: (r) =>
              r.loadedAt ? (
                <span title={formatDate(r.loadedAt)}>
                  {formatRelative(r.loadedAt)}
                </span>
              ) : (
                <span className="on-muted">—</span>
              ),
          },
          {
            key: "tables",
            label: "Tables",
            width: 110,
            type: "string",
            sortValue: (r) => r.tablesBehind || 0,
            render: tablesBehindText,
          },
          {
            key: "documentsWaiting",
            label: "Documents waiting",
            width: 160,
            type: "integer",
            render: (r) => r.documentsWaiting || 0,
          },
          {
            key: "sharedWith",
            label: "Shares tables with",
            width: 160,
            type: "string",
            sortable: false,
            render: (r) =>
              r.sharedWith?.length ? (
                <span
                  className="on-cell-text"
                  title={`Reloading it also re-reads ${r.sharedWith.join(", ")}’s mappings of the tables they share`}
                >
                  {r.sharedWith.join(", ")}
                </span>
              ) : (
                <span className="on-muted">—</span>
              ),
          },
          ...(onReload
            ? [
                {
                  key: "actions",
                  label: <span className="hf-sr-only">Actions</span>,
                  className: "on-actions",
                  width: 110,
                  sortable: false,
                  render: (r: FoundryLoadSubgraph) => {
                    const can = reloadEnabled(
                      r,
                      load,
                      live,
                      hidden,
                      offersLoad,
                    );
                    return (
                      <span title={can.enabled ? undefined : can.why}>
                        <Button
                          size="sm"
                          variant="ghost"
                          icon={RotateCcw}
                          aria-label={`Reload ${r.name}`}
                          disabled={!can.enabled}
                          onClick={() => onReload(r.name)}
                        >
                          Reload
                        </Button>
                      </span>
                    );
                  },
                },
              ]
            : []),
        ]}
      />
    </Section>
  );
}

/**
 * The Load dialog's Reload subgraphs of the current `load` from the dialog
 * of `version` (its agent draft, `bundle`): what it offers
 * (reloadChoices: a reload at the load's version, or a remap to `version`
 * once both versions are read), the subgraphs ticked (preselected as it
 * says each time the dialog opens, `opened` counting its openings, and each
 * time what it offers or `ticked` changes), why they can't be sent as
 * they are, and, for a remap, the sets whose documents it reads again.
 */
export function useReloadPlan(
  load: FoundryLoad | undefined,
  version: OntologyVersion,
  bundle: AgentBundle | undefined,
  ticked: string | undefined,
  opened: number,
) {
  const { id } = useWorkspace(),
    { id: o } = useOntology();
  const other = !!load?.versionId && load.versionId !== version.id;
  const loadVersion = useQuery({
    ...ontologyQueries.version(id, o, load?.versionId || ""),
    enabled: other,
  });
  const loadBundle = useMemo(
    () => (other ? bundleOf(loadVersion.data?.version) : bundle),
    [other, loadVersion.data, bundle],
  );
  const choices: ReloadChoices = reloadChoices(
    load,
    loadBundle?.layout ?? { kind: "whole" },
    version,
    loadBundle,
    bundle,
    ticked,
  );
  const [selected, setSelected] = useState<string[]>([]);
  // Preselected as offered, once each time the dialog opens or the offer's
  // kind or tick changes: the same row's Reload again starts on that row.
  const seeded = useRef("");
  const seed = `${opened}:${choices.kind}:${"toVersionId" in choices ? choices.toVersionId : ""}:${ticked || ""}`;
  useEffect(() => {
    if (seeded.current === seed) return;
    if (choices.kind !== "same" && choices.kind !== "remap") return;
    seeded.current = seed;
    setSelected(choices.rows.filter((r) => r.preselected).map((r) => r.name));
  }, [seed]);
  const toggle = (name: string, on: boolean) =>
    setSelected((s) =>
      on ? [...new Set([...s, name])] : s.filter((n) => n !== name),
    );
  const n = version.version ?? 0;
  const problem =
    choices.kind === "remap" && choices.refused
      ? `${notConfinedText(selected, n, choices.refused)}.`
      : selectionProblem(choices, selected, n);
  return {
    choices,
    selected,
    toggle,
    problem,
    // A remap's routes read again read these sets: every set the load reads
    // once it moves (either version's scope) for a route that reads every set.
    rereadSets:
      choices.kind === "remap" && loadBundle && bundle
        ? rereadSetIds(choices.rereads, bundle, loadBundle, [
            ...(version.documentSetIds || []),
            ...(loadVersion.data?.version?.documentSetIds || []),
          ])
        : [],
    // The load's version, read for a remap: failed, with its retry.
    reading: other
      ? {
          error: loadVersion.error,
          retry: () => void loadVersion.refetch(),
        }
      : undefined,
    layout: loadBundle?.layout,
  };
}

export type ReloadPlan = ReturnType<typeof useReloadPlan>;

/**
 * The checklist of Reload subgraphs: each subgraph with what a reload of
 * it re-reads (or that the remap changes it), a table it shares, and why it
 * can't be ticked (none can once a request was sent, `sent`); a remap the load can't take in place says why first and
 * offers the full load (`onLoadInFull`); then what it re-reads and spends,
 * and, for a remap that changes what some routes read, which of the
 * workspace's `sets` it reads every document of again.
 */
export function ReloadChecklist({
  plan,
  load,
  version,
  sent,
  sets,
  onLoadInFull,
}: {
  plan: ReloadPlan;
  load: FoundryLoad;
  version: OntologyVersion;
  sets: readonly FoundryDocumentSet[];
  // A request was sent with the dialog's token: the choice is that
  // token's, so it can't change (a retry is the same reload).
  sent: boolean;
  onLoadInFull: () => void;
}) {
  const { choices, selected, toggle } = plan;
  if (choices.kind === "none")
    return (
      <p className="on-muted" role="note">
        {choices.why}
      </p>
    );
  if (choices.kind === "reading")
    return plan.reading?.error ? (
      <div role="alert" className="hf-form-error on-reload-error">
        <span>
          Couldn’t read the current load’s version:{" "}
          {errorText(plan.reading.error)}
        </span>
        <Button size="sm" onClick={plan.reading.retry}>
          Retry
        </Button>
      </div>
    ) : (
      <SkeletonText lines={4} />
    );
  const n = version.version ?? 0;
  const names =
    plan.layout?.kind === "split"
      ? plan.layout.subgraphs.map((s) => s.name)
      : choices.rows.map((r) => r.name);
  const note = rowNote(load, version);
  const reread =
    choices.kind === "remap" &&
    rereadText(
      n,
      choices.rereads,
      // Until the sets are read, no name: never "a deleted set".
      sets.length ? scopeNames(plan.rereadSets, sets) : [],
      LOAD_LIMITS?.jobUsd,
    );
  return (
    <div className="on-stack on-reload">
      {choices.kind === "remap" && choices.refused && (
        <Callout
          icon={TriangleAlert}
          title={`v${n} needs a full load`}
          text={
            <Ticked
              text={`${notConfinedText(selected, n, choices.refused)}.`}
            />
          }
          action={
            <Button
              size="sm"
              variant="primary"
              disabled={sent}
              onClick={onLoadInFull}
            >
              Load v{n} in full
            </Button>
          }
        />
      )}
      {note && (
        <p className="on-muted" role="note">
          {note}
        </p>
      )}
      <fieldset className="on-reload-list">
        <legend className="hf-sr-only">Subgraphs to reload</legend>
        {choices.rows.map((r) => (
          <label
            key={r.name}
            className={`checkbox on-reload-row${r.blocked ? " is-blocked" : ""}`}
          >
            <input
              type="checkbox"
              checked={selected.includes(r.name)}
              disabled={!!r.blocked || sent}
              onChange={(e) => toggle(r.name, e.target.checked)}
            />
            <span className="on-reload-row-text">
              <span className="on-subgraph-name">
                <span
                  className="on-plan-hue"
                  aria-hidden
                  style={{ background: subgraphHue(names, r.name) }}
                />
                <span className="hf-mono">{r.name}</span>
              </span>
              <small className={r.changed ? undefined : "on-muted"}>
                {r.detail}
              </small>
              {r.shared && (
                <small className="on-muted">
                  <Ticked text={r.shared} />
                </small>
              )}
              {r.blocked && (
                <small className="on-muted">
                  <Ticked text={r.blocked} />
                </small>
              )}
            </span>
          </label>
        ))}
      </fieldset>
      <p className="on-muted">
        {reloadCostText(choices.rows, selected, LOAD_LIMITS?.jobUsd)}
      </p>
      {reread && (
        <p className="on-muted" role="note">
          <Ticked text={reread} />
        </p>
      )}
    </div>
  );
}
