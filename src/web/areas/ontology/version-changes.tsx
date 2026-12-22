import { useMemo, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Minus, PenLine, Plus } from "lucide-react";
import type { DefinitionItem, OntologyVersion } from "../../../shared/wfe";
import { Button, Dialog, Panel, Tag, formatNumber, type Tone } from "../../kit";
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

/**
 * A version page's "Changes from vN": counts first, then each list on
 * request, what it removed open while short. Nothing while there is
 * nothing to compare with, or it is read.
 */
export function VersionChanges({
  version,
  against,
}: {
  version: OntologyVersion;
  against?: ComparedWith;
}) {
  const { id: o } = useOntology();
  const comparison = useComparison(version, against?.id || "", !!against);
  if (!against || comparison.state === "none" || comparison.state === "loading")
    return null;
  if (comparison.state === "failed")
    return (
      <p className="on-muted on-changes-failed" role="status">
        Couldn’t read the version to compare with to show what changed.{" "}
        <button type="button" className="on-link" onClick={comparison.retry}>
          Retry
        </button>
      </p>
    );
  const { changes, against: other } = comparison,
    name = `v${other.version ?? "?"}`;
  const lists = LISTS.filter((l) => changes[l.key].length);
  return (
    <Panel
      className="on-changes"
      title={`Changes from ${name}`}
      subtitle={HOW[against.how](name)}
      actions={
        <Link className="on-link" to={paths.version(o, other.id)}>
          Open {name}
        </Link>
      }
    >
      {unchanged(changes) ? (
        <p className="on-muted">
          It defines the same items as {name}, descriptions aside.
        </p>
      ) : (
        <>
          <div className="on-changes-counts">
            {lists.map((l) => (
              <Tag key={l.key} tone={l.tone} icon={l.icon}>
                {formatNumber(changes[l.key].length)} {l.label.toLowerCase()}
              </Tag>
            ))}
          </div>
          {lists.map((l) => (
            <details
              key={l.key}
              className="on-advanced on-changes-list"
              open={l.key === "removed" && changes.removed.length <= 12}
            >
              <summary>
                {l.label} ({formatNumber(changes[l.key].length)})
              </summary>
              <ChangeList
                items={changes[l.key]}
                removed={l.key === "removed"}
              />
            </details>
          ))}
        </>
      )}
    </Panel>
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
