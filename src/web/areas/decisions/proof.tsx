import "../explore/explore.css";
import "../reviews/reviews.css";
import "./decisions.css";
import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { TriangleAlert } from "lucide-react";
import {
  parseEvidenceResult,
  parseExplainResult,
  type EntityRef,
} from "../../../shared/foundry-read";
import { Button, Tag, formatDate } from "../../kit";
import { paths } from "../../paths";
import { useOntology } from "../ontology/scope";
import { Callout } from "../ontology/parts";
import { AskVisual } from "../ontology/ask-visual";
import { citationHref, queryText } from "../ontology/ask-model";
import { CitationChip, useCitations } from "../ontology/citations";
import { refKey } from "../explore/rule-breaks";
import {
  Proof as ExplainProof,
  ruleLabel,
  type RefView,
} from "../explore/derived";
import { Evidence as QuoteEvidence } from "../reviews/review-card";
import {
  fromHistory,
  fromReadAnswer,
  parseImpact,
  readAtText,
  violationsSummary,
  type Entity,
  type Evidence,
  type Finding,
  type Proof,
  type Segment,
} from "./model";

// What a finding's page shows of its proof: its words with every value a
// chip to the evidence it comes from, each evidence as the Analyst draws an
// answer (its query, then a figure, chart or table), why a derived claim
// holds (the recorded explain read, drawn as an entity's Why is) and where
// the data came from (quotes and rows). Every string from the graph or a
// document renders as text: never markup, never a link built from it.

/** The DOM id of an evidence's card, which a value's chip scrolls to. */
export const evidenceDomId = (id: string) => `dd-evidence-${id}`;

/**
 * What the page needs to name and open what a finding shows: the entities'
 * pages (reading the finding's load), their names, and the naming rules of
 * its version.
 */
export type FindingView = {
  entityHref: (r: EntityRef) => string | undefined;
  refView: RefView;
  name: (r: EntityRef) => string | undefined;
  naming: RefView["naming"];
};

export function useFindingView(f: Finding): FindingView {
  const cited: EntityRef[] = [
    ...f.base.targets,
    ...(f.kind === "lead" ? [f.subject] : []),
    ...(f.kind === "decision" ? f.action.targets : []),
  ].map((e) => ({ type: e.type, id: e.id }));
  return useEntityLinks(f.base.loadId, f.base.versionId, cited);
}

/** Names and pages of entities of a load, read with one lookup in the background. */
export function useEntityLinks(
  loadId: string,
  versionId: string,
  cited: readonly EntityRef[],
): FindingView {
  const links = useCitations({ loadId, versionId }, cited);
  return useMemo(() => {
    const name = (r: EntityRef) => links.named.get(refKey(r));
    const ctx = {
      ...links,
      name: (r: EntityRef) => name(r) ?? r.id,
      result: () => "A result",
    };
    const entityHref = (r: EntityRef) => citationHref({ entity: r }, ctx);
    return {
      entityHref,
      name,
      naming: links.naming,
      refView: {
        loadId,
        naming: links.naming,
        name,
        to: entityHref,
      },
    };
    // `links` is a fresh object each render; what it holds is what matters.
  }, [links.named, links.naming, links.loadId, loadId]);
}

/** An entity as text: its name in the load, else its label as read, else its id; a link where it has a page. */
export function EntityLink({
  entity,
  view,
}: {
  entity: Entity;
  view: FindingView;
}) {
  const ref = { type: entity.type, id: entity.id };
  const label = view.name(ref) || entity.label || entity.id;
  const to = view.entityHref(ref);
  return to ? (
    <Link to={to} className="dd-entity">
      {label}
    </Link>
  ) : (
    <span className="dd-entity">{label}</span>
  );
}

/**
 * A finding's words: text, and each value as a chip that shows the evidence
 * it comes from (`onShow`). A value tied to no evidence is a name, shown
 * as one; a chip whose evidence the proof lacks (a list's, or one whose
 * answers were removed) is shown as text.
 */
export function Words({
  segments,
  proof,
  onShow,
}: {
  segments: readonly Segment[];
  proof?: Proof;
  onShow?: (evidence: string) => void;
}) {
  return (
    <>
      {segments.map((s, i) => {
        if ("text" in s) return <span key={i}>{s.text}</span>;
        if (!s.value) return null;
        const known =
          !!onShow &&
          !!s.evidence &&
          !!proof?.evidence.some((e) => e.id === s.evidence);
        return known ? (
          <CitationChip
            key={i}
            className="dd-chip"
            name={`${s.value}: show its evidence`}
            title="Show the evidence"
            onShow={() => onShow(s.evidence)}
          >
            {s.value}
          </CitationChip>
        ) : (
          <strong key={i} className="dd-value">
            {s.value}
          </strong>
        );
      })}
    </>
  );
}

/** One recorded read as the Analyst draws an answer, with when it was read and its query. */
export function EvidenceCard({
  ev,
  view,
  focused,
}: {
  ev: Evidence;
  view: FindingView;
  focused: boolean;
}) {
  const visual = ev.at.k === "history" ? fromHistory(ev) : fromReadAnswer(ev);
  const breaks = violationsSummary(ev);
  const { id: ontologyId } = useOntology();
  const loadId = ev.at.k === "history" ? "" : ev.at.loadId;
  const impact =
    ev.answer === undefined || !("impact" in ev.read)
      ? undefined
      : parseImpact(ev.answer);
  const text =
    visual && ev.at.k !== "history" ? queryText(visual.query) : undefined;
  return (
    <section
      id={evidenceDomId(ev.id)}
      className={focused ? "dd-evidence is-focused" : "dd-evidence"}
      aria-label={`Evidence ${ev.id}`}
    >
      <div className="dd-evidence-head">
        <Tag>{readAtText(ev.at)}</Tag>
        {ev.unfilled && (
          <Tag tone="warning">
            <TriangleAlert size={11} aria-hidden /> A rule here read an empty
            field
          </Tag>
        )}
      </div>
      {ev.answer === undefined ? (
        <p className="on-muted">
          Its answer was removed once it had been stale for 30 days. The claims
          remain; the numbers don’t.
        </p>
      ) : impact ? (
        <ul className="dd-impact" data-replay-block>
          {impact.lost.map((p) => (
            <li key={`lost:${p}`}>Lost: {ruleLabel(p)}</li>
          ))}
          {impact.resolved.map((p) => (
            <li key={`resolved:${p}`}>Resolved: {ruleLabel(p)}</li>
          ))}
          {impact.opened.map((p) => (
            <li key={`opened:${p}`}>Opened: {ruleLabel(p)}</li>
          ))}
          {impact.gained.map((p) => (
            <li key={`gained:${p}`}>Gained: {ruleLabel(p)}</li>
          ))}
        </ul>
      ) : breaks ? (
        <p data-replay-block>
          {breaks.total === 1 ? "1 break" : `${breaks.total} breaks`}
          {breaks.constraint && (
            <>
              {" "}
              of <code>{breaks.constraint}</code>
            </>
          )}{" "}
          {loadId && (
            <Link
              to={paths.loadRuleBreaks(ontologyId, loadId, breaks.constraint)}
            >
              See them
            </Link>
          )}
        </p>
      ) : visual ? (
        <div data-replay-block>
          <AskVisual
            output={visual.output}
            query={visual.query}
            hint={{
              ...(visual.kind ? { kind: visual.kind } : {}),
              ...(visual.title ? { title: visual.title } : {}),
            }}
            href={view.entityHref}
            naming={view.naming}
          />
        </div>
      ) : (
        <p className="on-muted">This read can’t be drawn here.</p>
      )}
      {text && (
        <details className="dd-query">
          <summary>The query</summary>
          <p>
            <code>{text.path}</code>
          </p>
          {text.filters.length > 0 && (
            <ul>
              {text.filters.map((f) => (
                <li key={f}>{f}</li>
              ))}
            </ul>
          )}
          <p>{text.returns}</p>
        </details>
      )}
    </section>
  );
}

/** A claim's explain read, drawn as an entity's Why is, once opened. */
function WhyChain({ ev, view }: { ev: Evidence; view: FindingView }) {
  const [open, setOpen] = useState(false);
  const explain =
    ev.answer === undefined ? undefined : parseExplainResult(ev.answer);
  const asked = ev.read.explain;
  const what =
    typeof asked === "object" && asked && "pred" in asked
      ? `Why ${ruleLabel(String(asked.pred).split(/:(.*)/)[1] ?? String(asked.pred))} holds`
      : "Why it holds";
  return (
    <div className="dd-why">
      <Button
        size="sm"
        variant="ghost"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        {open ? `Hide: ${what}` : what}
      </Button>
      {open &&
        (explain ? (
          <div className="ex-why" data-replay-block>
            <ExplainProof proof={explain} view={view.refView} />
          </div>
        ) : (
          <p className="on-muted">
            {ev.answer === undefined
              ? "Its answer was removed once it had been stale for 30 days."
              : "This explanation can’t be read."}
          </p>
        ))}
    </div>
  );
}

/**
 * The explain reads the proof's why chains name, each once: what a derived,
 * flag or violation claim holds because of. A chain that names a read of
 * another kind is drawn as any evidence is.
 */
export function whyChains(proof: Proof) {
  const seen = new Set<string>();
  return proof.why.filter((w) => {
    const ev = proof.evidence.find((e) => e.id === w.evidence);
    return (
      !!ev &&
      "explain" in ev.read &&
      !seen.has(w.evidence) &&
      !!seen.add(w.evidence)
    );
  });
}

/** "Why": the derived claims' explanations the proof recorded. */
export function WhySection({
  proof,
  view,
}: {
  proof: Proof;
  view: FindingView;
}) {
  const chains = whyChains(proof);
  if (!chains.length) return null;
  return (
    <section className="dd-section" aria-label="Why">
      <h3>Why</h3>
      {chains.map((w) => {
        const ev = proof.evidence.find((e) => e.id === w.evidence);
        return ev && <WhyChain key={w.evidence} ev={ev} view={view} />;
      })}
    </section>
  );
}

/** Where the data came from: the quotes and rows the proof recorded for up to three targets. */
export function Provenance({ proof }: { proof: Proof }) {
  const items = proof.provenance.flatMap((id) => {
    const ev = proof.evidence.find((e) => e.id === id);
    const found =
      ev?.answer === undefined ? undefined : parseEvidenceResult(ev.answer);
    return found?.items ?? [];
  });
  if (!items.length) return null;
  return (
    <section
      className="dd-section"
      aria-label="Where it comes from"
      data-replay-block
    >
      <h3>Where it comes from</h3>
      <ul className="dd-provenance">
        {items.map((it, i) => (
          <li key={i}>
            {it.kind === "quote" ? (
              <QuoteEvidence
                at={{
                  documentId: it.documentId,
                  section: it.section,
                  start: it.start,
                  end: it.end,
                }}
                quote={it.quote}
              />
            ) : (
              <p>
                A row of <code>{it.source}</code>
                {it.mapping ? <> ({it.mapping})</> : null}, key{" "}
                <code>{it.rowKey}</code>
              </p>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}

/** "Measured on …" for a finding: its day and the load it read. */
export const measuredText = (f: Finding) =>
  f.base.askedOn
    ? `Measured ${formatDate(f.base.askedOn, false)}`
    : "Measured on its load";

/** Words for what a proof can't show: expired or never loaded. */
export function ProofGone({ expired }: { expired: boolean }) {
  return (
    <Callout
      icon={TriangleAlert}
      tone="muted"
      title={expired ? "Its numbers were removed" : "No proof is kept"}
      text={
        expired
          ? "Its answers were removed once it had been stale for 30 days; the next run measures it again."
          : "A dismissed finding keeps no proof. Restore it to see what it rests on."
      }
    />
  );
}
