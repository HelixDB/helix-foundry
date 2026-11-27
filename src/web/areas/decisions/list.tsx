import "./decisions.css";
import { Link } from "react-router-dom";
import { Tag, cx, formatRelative, useNow } from "../../kit";
import {
  GROUPS,
  GROUP_LABELS,
  KIND_LABELS,
  findingTags,
  groupFindings,
  statusLabel,
  type Finding,
} from "./model";
import { decisionsPaths as paths, type View } from "./paths";
import { Words } from "./proof";
import { LeadSubject } from "./leads";

// The page's list: the tab's findings by where they stand (New, Kept, No
// longer holds, and Dismissed while shown), each a row that opens its page.
// A row shows the words without chips (the proof is the page's), what it is,
// where it stands and how long ago it was last measured.

export function FindingRow({
  f,
  ontologyId,
  view,
  goals,
}: {
  f: Finding;
  ontologyId: string;
  view: View;
  goals: ReadonlyMap<string, string>;
}) {
  const now = useNow(60_000);
  const b = f.base;
  const goal = b.goalId ? goals.get(b.goalId) : undefined;
  return (
    <li>
      <Link
        to={paths.finding(ontologyId, b.fingerprint, view)}
        className={cx("dd-row", b.status.kind === "new" && "is-new")}
      >
        <span className="dd-row-head">
          <Tag>{KIND_LABELS[f.kind]}</Tag>
          <Tag
            tone={
              b.status.kind === "new"
                ? "accent"
                : b.status.kind === "stale"
                  ? "warning"
                  : "neutral"
            }
          >
            {statusLabel(f)}
          </Tag>
          {findingTags(f).map((t) => (
            <Tag
              key={t.id}
              tone={t.id === "challenged" ? "warning" : "neutral"}
            >
              {t.label}
            </Tag>
          ))}
          {goal && <span title="Its goal">For: {goal}</span>}
          {b.lastSeenAt && <span>{formatRelative(b.lastSeenAt, now)}</span>}
        </span>
        {f.kind === "lead" && <LeadSubject f={f} />}
        <span className="dd-row-words">
          <Words segments={b.segments} />
        </span>
      </Link>
    </li>
  );
}

export function FindingList({
  findings,
  ontologyId,
  view,
  goals,
}: {
  findings: readonly Finding[];
  ontologyId: string;
  view: View;
  goals: ReadonlyMap<string, string>;
}) {
  const groups = groupFindings(findings);
  return (
    <>
      {GROUPS.map((g) =>
        groups[g].length ? (
          <section key={g} className="dd-group" aria-label={GROUP_LABELS[g]}>
            <h2>{GROUP_LABELS[g]}</h2>
            <ul className="dd-rows">
              {groups[g].map((f) => (
                <FindingRow
                  key={f.base.fingerprint}
                  f={f}
                  ontologyId={ontologyId}
                  view={view}
                  goals={goals}
                />
              ))}
            </ul>
          </section>
        ) : null,
      )}
    </>
  );
}
