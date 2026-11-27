import "./decisions.css";
import { ruleLabel } from "../explore/derived";
import {
  claimEvidence,
  compareText,
  evalOperand,
  numberText,
  parseImpact,
  type Finding,
  type Flip,
  type Proof,
  type Removal,
} from "./model";
import { evidenceDomId, type FindingView } from "./proof";

// "What would flip it": what a decision rests on, as the gate computed it
// from the recorded answers: a margin of one of its claims (it changes when
// that reaches zero) and removals the engine verified (take that fact away
// and the predicate it watches is lost, or the constraint resolved). A
// grantee who doesn't read everything an impact read covers sees fewer
// flips, never other ones.

function removalText(r: Removal, view: FindingView): string {
  const name = (e: { type: string; id: string }) => view.name(e) ?? e.id;
  return r.k === "fact"
    ? `the fact ${name(r.subject)} ${r.link} ${name(r.object)}`
    : `the ${r.prop.replace(/_/g, " ")} of ${name(r.entity)}`;
}

function Item({
  flip,
  proof,
  view,
  onShow,
}: {
  flip: Flip;
  proof?: Proof;
  view: FindingView;
  onShow: (evidence: string) => void;
}) {
  if (flip.kind === "threshold") {
    const claim = proof?.claims.find((c) => c.id === flip.claim);
    const margin = proof ? evalOperand(flip.margin, proof) : undefined;
    const said =
      claim?.kind === "compare" && proof
        ? compareText(claim, proof)
        : undefined;
    const evidence = proof ? claimEvidence(proof, [flip.claim]) : [];
    return (
      <li className="dd-flip" data-flip="threshold">
        <p>
          {said ? (
            <>
              <strong>{said}</strong> holds
            </>
          ) : (
            <>A claim it rests on holds</>
          )}
          {margin !== undefined && (
            <>
              {" "}
              by a margin of <strong>{numberText(margin)}</strong>
            </>
          )}
          . The decision changes when that reaches zero.
        </p>
        {evidence.length > 0 && (
          <p className="dd-flip-links">
            {evidence.map((e) => (
              <button
                key={e.id}
                type="button"
                className="db-retry"
                onClick={() => onShow(e.id)}
              >
                Show the evidence
              </button>
            ))}
          </p>
        )}
      </li>
    );
  }
  const ev = proof?.evidence.find((e) => e.id === flip.impact);
  const impact =
    ev && ev.answer !== undefined ? parseImpact(ev.answer) : undefined;
  const ends = impact?.resolved.includes(flip.pred)
    ? `the constraint ${ruleLabel(flip.pred)} is resolved`
    : `${ruleLabel(flip.pred)} is lost`;
  return (
    <li className="dd-flip" data-flip="verified">
      <p>
        Take away <strong>{removalText(flip.removal, view)}</strong> and{" "}
        <strong>{ends}</strong>
        {impact ? "." : ": the engine checked this."}
      </p>
      {ev && (
        <p className="dd-flip-links">
          <a
            className="db-retry"
            href={`#${evidenceDomId(ev.id)}`}
            onClick={(e) => {
              e.preventDefault();
              onShow(ev.id);
            }}
          >
            Show the impact read
          </a>
        </p>
      )}
    </li>
  );
}

export function Flips({
  finding,
  proof,
  view,
  onShow,
}: {
  finding: Finding & { kind: "decision" };
  proof?: Proof;
  view: FindingView;
  onShow: (evidence: string) => void;
}) {
  if (!finding.flips.length) return null;
  return (
    <section className="dd-section" aria-label="What would flip it">
      <h3>What would flip it</h3>
      <ul className="dd-flips">
        {finding.flips.map((f, i) => (
          <Item key={i} flip={f} proof={proof} view={view} onShow={onShow} />
        ))}
      </ul>
    </section>
  );
}
