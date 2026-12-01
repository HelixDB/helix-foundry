import { useMemo } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Minus, PenLine, Plus } from "lucide-react";
import type { OntologyVersion } from "../../../shared/wfe";
import { Button, Dialog, Panel, Tag, formatNumber, type Tone } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { versionFormat } from "./format";
import {
  baseRefusal,
  bundleChanges,
  changeCount,
  changeGroups,
  changesText,
  readAgentBundle,
  removedText,
  type BundleChanges,
  type ItemChange,
} from "./model";
import { ontologyQueries } from "./queries";
import { useOntology } from "./scope";

/**
 * What `version` changed from the version `againstId`, both of this
 * ontology, by their draft items (bundleChanges):
 * - none: nothing to compare (no `againstId`, the same version, either not
 *   an agent draft, read without its definition, or projected for a
 *   restricted reader, which keeps no items);
 * - loading: `againstId` is being read;
 * - failed: it couldn't be read, with a retry;
 * - ready: the changes, and the version compared with.
 * `enabled` false reads nothing (none), so a caller may hold it back.
 */
export type Comparison =
  | { state: "none" }
  | { state: "loading" }
  | { state: "failed"; message: string; retry: () => void }
  | { state: "ready"; changes: BundleChanges; against: OntologyVersion };

export function useComparison(
  version: OntologyVersion | undefined,
  againstId: string,
  enabled = true,
): Comparison {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology();
  const comparable =
    enabled &&
    !!version &&
    !!againstId &&
    againstId !== version.id &&
    versionFormat(version) === "agent_bundle" &&
    !!version.definition;
  const against = useQuery({
    ...ontologyQueries.version(ws, o, againstId),
    enabled: comparable,
  });
  const other = against.data?.version;
  const changes = useMemo(
    () =>
      comparable &&
      other &&
      versionFormat(other) === "agent_bundle" &&
      other.definition
        ? bundleChanges(
            readAgentBundle(other.definition),
            readAgentBundle(version!.definition),
          )
        : undefined,
    [comparable, other, version],
  );
  if (!comparable) return { state: "none" };
  if (against.isPending) return { state: "loading" };
  if (against.isError)
    return {
      state: "failed",
      message: against.error.message,
      retry: () => void against.refetch(),
    };
  return changes && other
    ? { state: "ready", changes, against: other }
    : { state: "none" };
}

const HOW: Record<"built" | "scratch" | "edited", (v: string) => string> = {
  built: (v) => `Built on ${v}: the draft started from everything ${v} has.`,
  scratch: (v) => `Started over from the sources while ${v} was current.`,
  edited: (v) => `Edited from ${v}.`,
};

const LISTS: {
  key: keyof BundleChanges;
  label: string;
  tone: Tone;
  icon: typeof Plus;
}[] = [
  { key: "removed", label: "Removed", tone: "danger", icon: Minus },
  { key: "added", label: "Added", tone: "success", icon: Plus },
  { key: "changed", label: "Changed", tone: "neutral", icon: PenLine },
];

/** Items grouped by kind, each kind's name then its items. */
export function ChangeList({
  items,
  removed,
}: {
  items: readonly ItemChange[];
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
              {g.items.map((i) => (
                <li key={i.id} title={i.id}>
                  {removed && <span className="hf-sr-only">Removed: </span>}
                  <span className="on-changes-name">{i.name}</span>
                  {i.probe && (
                    <Tag className="on-changes-tag">
                      Found in sample documents
                    </Tag>
                  )}
                </li>
              ))}
            </ul>
          </dd>
        </div>
      ))}
    </dl>
  );
}

/**
 * A generated version's "Changes from vN": against the version its
 * generation built on, the one current when it started over, or the one a
 * revision edited (comparedWith). Counts first, then each list on request,
 * what it removed open while short. Nothing for a version with nothing to
 * compare with.
 */
export function VersionChanges({
  version,
  against,
}: {
  version: OntologyVersion;
  against?: { id: string; how: "built" | "scratch" | "edited" };
}) {
  const { id: o } = useOntology();
  const comparison = useComparison(version, against?.id || "");
  if (!against) return null;
  if (comparison.state === "none" || comparison.state === "loading")
    return null;
  if (comparison.state === "failed")
    return (
      <p className="on-muted on-changes-failed" role="status">
        Couldn’t read the version it came from to show what changed.{" "}
        <button type="button" className="on-link" onClick={comparison.retry}>
          Retry
        </button>
      </p>
    );
  const { changes, against: base } = comparison,
    name = `v${base.version ?? "?"}`,
    count = changeCount(changes);
  return (
    <Panel
      className="on-changes"
      title={`Changes from ${name}`}
      subtitle={HOW[against.how](name)}
      actions={
        <Link className="on-link" to={paths.version(o, base.id)}>
          Open {name}
        </Link>
      }
    >
      {count === 0 ? (
        <p className="on-muted">
          Nothing changed: every item of {name} reads the same here.
        </p>
      ) : (
        <>
          <div className="on-changes-counts">
            {LISTS.filter((l) => changes[l.key].length).map((l) => (
              <Tag key={l.key} tone={l.tone} icon={l.icon}>
                {formatNumber(changes[l.key].length)} {l.label.toLowerCase()}
              </Tag>
            ))}
          </div>
          {LISTS.filter((l) => changes[l.key].length).map((l) => (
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
 * The line a generation's page gives its version's changes: "Compared with
 * v2: 3 added, 1 changed and 2 removed. See what changed". Nothing while
 * there is nothing to compare or it is read.
 */
export function ChangesLine({
  version,
  against,
}: {
  version: OntologyVersion | undefined;
  against?: { id: string };
}) {
  const { id: o } = useOntology();
  const comparison = useComparison(version, against?.id || "");
  if (comparison.state !== "ready" || !version) return null;
  const { changes, against: base } = comparison;
  return (
    <p className="on-changes-line">
      Compared with v{base.version ?? "?"}: {changesText(changes)}
      {changes.removed.length > 0 && (
        <span className="on-changes-lacks">
          {" "}
          (it lacks {removedText(changes.removed, 3)})
        </span>
      )}
      .{" "}
      {changeCount(changes) > 0 && (
        <Link className="on-link" to={paths.version(o, version.id)}>
          See what changed
        </Link>
      )}
    </p>
  );
}

/**
 * Make current's confirmation when the version lacks items the current one
 * has: it lists them by kind and offers both ways, keeping the current
 * version (focused, as Escape and the backdrop do) or making this one
 * current without them, and a way to draft again on the current version
 * with the same goal (`goal`, its generation's, once read) when that one
 * can be built on.
 */
export function RemovedDialog({
  version,
  current,
  removed,
  goal,
  pending,
  confirmLabel = "Make current without them",
  onConfirm,
  onCancel,
}: {
  version: OntologyVersion;
  current: OntologyVersion;
  removed: readonly ItemChange[];
  goal?: string;
  pending: boolean;
  confirmLabel?: string;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const { id: o } = useOntology();
  const next = `v${version.version ?? "?"}`,
    now = `v${current.version ?? "?"}`,
    n = removed.length;
  return (
    <Dialog
      title={`Make version ${version.version ?? "?"} current?`}
      description={`${next} lacks ${n === 1 ? "one item" : `${formatNumber(n)} items`} that ${now} has. Once ${next} is current, new loads stop writing ${n === 1 ? "it" : "them"}.`}
      onClose={onCancel}
      size="md"
      className="on-removed-dialog"
      footer={
        <>
          <Button data-autofocus="" onClick={onCancel}>
            Keep {now} current
          </Button>
          <Button variant="primary" pending={pending} onClick={onConfirm}>
            {confirmLabel}
          </Button>
        </>
      }
    >
      <div className="on-changes-removed">
        <ChangeList items={removed} removed />
      </div>
      {baseRefusal(current) === "" && (
        <p className="on-muted">
          To try again from {now} with what this draft was for, draft again on{" "}
          {now}: the new draft starts from everything {now} has.{" "}
          <Link
            className="on-link"
            to={paths.generate(o, {
              baseVersionId: current.id,
              ...(goal !== undefined ? { goal } : {}),
            })}
          >
            Generate again on {now}
          </Link>
        </p>
      )}
    </Dialog>
  );
}
