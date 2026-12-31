import { useId, useMemo, useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Minus, PenLine, Plus } from "lucide-react";
import type { DefinitionItem, OntologyVersion } from "../../../shared/wfe";
import {
  Button,
  Dialog,
  Skeleton,
  Tag,
  formatNumber,
  type Tone,
} from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { versionFormat } from "./format";
import { ontologyQueries } from "./queries";
import { useOntology } from "./scope";
import {
  changeGroups,
  definitionChanges,
  dropsDecisions,
  unchanged,
  type ComparedWith,
  type DefinitionChanges,
} from "./version-changes-model";
import { errorText } from "../../api";

/**
 * How `version` differs from the version `againstId` of this ontology
 * (definitionChanges), reading either one whose definition isn't in hand:
 * - none: nothing to compare (`enabled` false, no `againstId`, the same
 *   version, or two that can't be compared: other formats, or a definition
 *   that doesn't read);
 * - loading: a version is being read;
 * - failed: one couldn't be read, with a retry;
 * - ready: the changes, and the version compared with.
 */
export type Comparison =
  | { state: "none" }
  | { state: "loading" }
  | { state: "failed"; message: string; retry: () => void }
  | { state: "ready"; changes: DefinitionChanges; against: OntologyVersion };

export function useComparison(
  version: OntologyVersion,
  againstId: string,
  enabled = true,
): Comparison {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology();
  const on = enabled && !!againstId && againstId !== version.id;
  // A list's version comes without its definition: read it whole.
  const self = useQuery({
    ...ontologyQueries.version(ws, o, version.id),
    enabled: on && !version.definition,
  });
  const other = useQuery({
    ...ontologyQueries.version(ws, o, againstId),
    enabled: on,
  });
  const next = version.definition ? version : self.data?.version,
    against = other.data?.version;
  // Parsed only while asked for: Make current's stays closed most renders.
  const changes = useMemo(
    () =>
      on && next && against ? definitionChanges(against, next) : undefined,
    [on, next, against],
  );
  if (!on) return { state: "none" };
  const failed = [other, ...(version.definition ? [] : [self])].find(
    (q) => q.isError,
  );
  if (failed)
    return {
      state: "failed",
      message: errorText(failed.error),
      retry: () => void failed.refetch(),
    };
  if (!next || !against) return { state: "loading" };
  return changes ? { state: "ready", changes, against } : { state: "none" };
}

const LISTS: {
  key: keyof DefinitionChanges;
  label: string;
  tone: Tone;
  icon: typeof Plus;
}[] = [
  { key: "removed", label: "Removed", tone: "danger", icon: Minus },
  { key: "added", label: "Added", tone: "success", icon: Plus },
  { key: "changed", label: "Changed", tone: "neutral", icon: PenLine },
];

/** Items grouped by kind: each kind's name, then its items' names. */
export function ChangeList({
  items,
  removed,
}: {
  items: readonly DefinitionItem[];
  // Removed items read apart: struck through in the danger tone.
  removed?: boolean;
}) {
  return (
    <dl
      className={removed ? "on-changes-groups is-removed" : "on-changes-groups"}
    >
      {changeGroups(items).map((g) => (
        <div key={g.kind}>
          <dt>{g.label}</dt>
          <dd>
            <ul>
              {g.names.map((name) => (
                <li key={name}>
                  {removed && <span className="hf-sr-only">Removed: </span>}
                  <span className="on-changes-name">{name}</span>
                </li>
              ))}
            </ul>
          </dd>
        </div>
      ))}
    </dl>
  );
}

const HOW: Record<ComparedWith["how"], (v: string) => string> = {
  current: (v) =>
    `${v} is the current version. Making this one current replaces it.`,
  base: (v) => `${v} was current when this version was drafted.`,
  edited: (v) => `This version edits ${v}.`,
};

/** The read of the generation that made a version, off when none did. */
export type Origin = {
  isLoading: boolean;
  isError: boolean;
  refetch: () => unknown;
};

/**
 * A version page's "Changes from vN", above its graph: one row of a height
 * of its own from the page's first paint, whatever is still being read or
 * comes of it, so nothing under it moves. It says how many items the version
 * removes, adds and changes, or that the two can't be compared or read; what
 * each is opens under it on request, removed ones first and open while few.
 * `against` is undefined until `origin` (the version's generation, which
 * names what it was drafted from) is read, or when there is none.
 */
export function VersionChanges({
  version,
  against,
  origin,
}: {
  version: OntologyVersion;
  against?: ComparedWith;
  origin: Origin;
}) {
  const { id: o } = useOntology(),
    body = useId(),
    [open, setOpen] = useState(false);
  const comparison = useComparison(version, against?.id || "", !!against);
  const retry = !against
    ? origin.isError && origin.refetch
    : comparison.state === "failed" && comparison.retry;
  const ready = against && comparison.state === "ready" ? comparison : null,
    name = `v${ready?.against.version ?? "?"}`,
    lists = ready ? LISTS.filter((l) => ready.changes[l.key].length) : [];
  // An ontology's first version came from none before it.
  if (!against && (version.version === 1 || !version.generationId)) return null;
  return (
    <section className="on-changes" aria-label="Changes">
      <div className="on-changes-row">
        {ready ? (
          <>
            <h3>Changes from {name}</h3>
            {unchanged(ready.changes) ? (
              <span className="on-muted">
                None: it defines the same items, descriptions aside.
              </span>
            ) : (
              <>
                <span className="on-changes-counts">
                  {lists.map((l) => (
                    <Tag key={l.key} tone={l.tone} icon={l.icon}>
                      {formatNumber(ready.changes[l.key].length)}{" "}
                      {l.label.toLowerCase()}
                    </Tag>
                  ))}
                </span>
                <Button
                  size="sm"
                  variant="ghost"
                  aria-expanded={open}
                  aria-controls={body}
                  onClick={() => setOpen(!open)}
                >
                  {open ? "Hide changes" : "Show changes"}
                </Button>
              </>
            )}
          </>
        ) : (!against && origin.isLoading) || comparison.state === "loading" ? (
          <span role="status" aria-label="Loading what changed">
            <Skeleton width={220} />
          </span>
        ) : retry ? (
          <p className="on-muted" role="status">
            Couldn’t read the version to compare with to show what changed.{" "}
            <button
              type="button"
              className="on-link"
              onClick={() => void retry()}
            >
              Retry
            </button>
          </p>
        ) : (
          <p className="on-muted">
            {against
              ? `What changed can’t be listed: it can’t be compared with ${against.how === "current" ? "the current version" : "the version it came from"}.`
              : "It was drafted afresh, from no version before it."}
          </p>
        )}
      </div>
      {ready && open && (
        <div id={body} className="on-changes-body">
          <p className="on-muted">
            {HOW[against!.how](name)}{" "}
            <Link className="on-link" to={paths.version(o, ready.against.id)}>
              Open {name}
            </Link>
          </p>
          {lists.map((l) => (
            <details
              key={l.key}
              className="on-advanced on-changes-list"
              open={l.key === "removed" && ready.changes.removed.length <= 12}
            >
              <summary>
                {l.label} ({formatNumber(ready.changes[l.key].length)})
              </summary>
              <ChangeList
                items={ready.changes[l.key]}
                removed={l.key === "removed"}
              />
            </details>
          ))}
        </div>
      )}
    </section>
  );
}

/**
 * Make current's confirmation when the version lacks what the current one
 * defines: it lists them by kind and offers both ways, keeping the current
 * version (focused, as Escape and the backdrop do) or making this one
 * current without them. Switching back is no undo when set-current deletes
 * review decisions about them (dropsDecisions): it says so instead.
 */
export function RemovedDialog({
  version,
  current,
  removed,
  pending,
  onConfirm,
  onCancel,
  children,
}: {
  version: OntologyVersion;
  current: OntologyVersion;
  removed: readonly DefinitionItem[];
  pending: boolean;
  onConfirm: () => void;
  onCancel: () => void;
  // Said below the list: what else the version makes current.
  children?: ReactNode;
}) {
  const next = `v${version.version ?? "?"}`,
    now = `v${current.version ?? "?"}`,
    n = removed.length;
  const back = dropsDecisions(versionFormat(version), removed)
    ? `Review decisions about the types and properties it lacks are deleted, and making ${now} current again doesn’t bring them back.`
    : "You can switch back at any time.";
  return (
    <Dialog
      title={`Make version ${version.version ?? "?"} current?`}
      description={`${next} lacks ${n === 1 ? "one thing" : `${formatNumber(n)} things`} that ${now}, the current version, defines. Once ${next} is current, new loads stop writing ${n === 1 ? "it" : "them"}. ${back}`}
      onClose={onCancel}
      size="md"
      className="on-removed-dialog"
      footer={
        <>
          <Button data-autofocus="" onClick={onCancel}>
            Keep {now} current
          </Button>
          <Button variant="danger" pending={pending} onClick={onConfirm}>
            Make current without {n === 1 ? "it" : "them"}
          </Button>
        </>
      }
    >
      <div className="on-changes-removed">
        <ChangeList items={removed} removed />
      </div>
      {children}
    </Dialog>
  );
}
