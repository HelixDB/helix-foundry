import "../explore/explore.css";
import "../documents/documents.css";
import { Fragment, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type {
  FoundryLoad,
  FoundryReviewChoice,
  FoundryReviewDecision,
  ReviewDecision,
  ReviewDrawn,
} from "../../../shared/wfe";
import { Button, ButtonLink, Select } from "../../kit";
import { paths } from "../../paths";
import { ApiError, errorText } from "../../api";
import { canManage, useWorkspace } from "../../ui";
import { ontologyQueries } from "../ontology/queries";
import { useOntology } from "../ontology/scope";
import { spanAnchor } from "../documents/model";
import { valueText } from "../explore/model";
import { deleteReviewDecision, reviewQueries, settleReview } from "./api";
import { aType, choicesOf, notInDataText } from "./choices";
import { EnterValue } from "./enter-value";
import type { Naming } from "../explore/naming";
import {
  approvalOf,
  decidedText,
  holdingEnds,
  holdsDecided,
  isUndoableLink,
  isWeakLink,
  loadRead,
  rejectionOf,
  matchesReview,
  propValueText,
  refusalText,
  resolvedText,
  takenBack,
  takenBackOf,
  waitingText,
  WEAK_LINK_TEXT,
  type Candidate,
  type ReleaseStatus,
  type Settle,
  type Settleable,
  type Unsettled,
} from "./model";

type ReleaseSettle = Extract<Settle, { kind: "release" }>;

/** A review's candidates, each by name and linked to its page when the read found it. */
function Candidates({
  candidates,
  link,
}: {
  candidates: Candidate[];
  link: (path: string) => string;
}) {
  const { id: o } = useOntology();
  return candidates.map((c, i) => (
    <Fragment key={c.key}>
      {i > 0 && ", "}
      {c.entity ? (
        <Link to={link(paths.entity(o, c.entity.id))}>{c.entity.name}</Link>
      ) : (
        c.key
      )}
    </Fragment>
  ));
}

/**
 * A link to the review of each of a held claim's names (`ends`) whose place
 * the page read: the document's Needs review (`docId`), at the name. One
 * name's reads "Review that name"; of two, each says which.
 */
function NameReviews({
  ends,
  docId,
  link,
}: {
  ends: readonly Unsettled[];
  docId: string;
  link: (path: string) => string;
}) {
  const { id: o } = useOntology();
  return ends.map(({ name, at }) =>
    at ? (
      <Fragment key={`${at.section}-${at.start}`}>
        {" "}
        <Link
          to={`${link(paths.document(o, docId, "review"))}#${spanAnchor(at.section, at.start)}`}
        >
          {ends.length > 1 ? `Review “${name}”` : "Review that name"}
        </Link>
      </Fragment>
    ) : null,
  );
}

/**
 * What approving a held claim does: its ends in order, its link, its
 * properties as stored. On a link that holds one value (`single`, also when
 * the version isn't known) the approval decides the link (contract 4.14.0),
 * as the engine dates it: from the date its quote gives, else its
 * document's, else the day it is first approved; one of a date still to come
 * beats nothing until then: where the link holds another value the engine
 * refuses it as `conflict`, and a load or resend after the date writes it. It
 * replaces what the link holds of no date or dated up to then, which a
 * claim held as conflicting with it (`conflict`) says; a statement dated
 * later, approved or not, still holds the link, so it promises no edge; of
 * two approvals the one first decided later decides (approving again keeps
 * the first time). The
 * ends whose names the load linked on less than a name, where that holds the
 * claim (`holding`, holdingEnds), are named as the document writes them,
 * each with the way to its review.
 */
export function ClaimWritten({
  settle,
  single,
  holding,
  link: to,
}: {
  settle: ReleaseSettle;
  single: boolean;
  holding: readonly Unsettled[];
  link: (path: string) => string;
}) {
  const { link, statement: s, named, differs } = settle;
  const props = Object.entries(s.props);
  return (
    <>
      <p>
        {single ? "Approving states" : "Approving writes"}:{" "}
        <strong>{s.subject.name}</strong> ({s.subject.type}){" "}
        <span aria-label="to">→</span> <code>{link}</code>{" "}
        <span aria-label="to">→</span> <strong>{s.object.name}</strong> (
        {s.object.type})
      </p>
      {single && (
        <p role="note">
          This link holds one value. An approval makes this its value from the
          date this sentence gives, else its document’s date, else the day it is
          first approved; a sentence dated ahead replaces nothing until that
          date, and stays held meanwhile if the link holds another value. It
          replaces what the link holds of no date or dated up to then, whose
          evidence stays. A statement dated later, approved or not, still holds
          the link, and then this is kept as evidence only. Of two approvals,
          the one first approved later decides.
          {settle.conflict &&
            " It conflicts with what the graph holds: approving replaces that value unless it is dated later, though not a property of the same fact that differs, which keeps it held."}
        </p>
      )}
      {holding.length > 0 && (
        <p role="note">
          {holding
            .map((u) => `“${u.name}” is ${WEAK_LINK_TEXT[u.by]}. `)
            .join("")}
          Settle {holding.length > 1 ? "those names" : "that name"} too, or this
          stays held.
          <NameReviews ends={holding} docId={settle.docId} link={to} />
        </p>
      )}
      {props.length > 0 && (
        <ul aria-label="Written with it">
          {props.map(([name, value]) => (
            <li key={name}>
              {name}: {value}
            </li>
          ))}
        </ul>
      )}
      {differs && (
        <p role="note">
          This sentence is read more than one way, and no approval can say
          which, so it stays held.
        </p>
      )}
      {!named && !differs && (
        <p className="on-muted">
          An end isn’t in the graph yet: approving creates it if the ontology
          lets documents create it. If it’s a name your data doesn’t hold, the
          claim stays held until that name is settled.
        </p>
      )}
    </>
  );
}

/** What rejecting a held claim or value does, under its button. */
const REJECT_NOTE = (
  <p className="on-muted">
    Reject it if it’s wrong: nothing is written, and it leaves Needs review in
    this load and later ones. Remove the decision under Saved decisions to list
    it again.
  </p>
);

/**
 * Decisions a page holds already, for SettleReview to read in place of
 * every decision of the ontology, and how it hears of each it saves.
 */
export type HeldDecisions = {
  list: readonly FoundryReviewDecision[];
  onSaved: (d: FoundryReviewDecision) => void;
};

/**
 * Settles a review of the load the page shows (`load`); only the current one
 * settles. A name is saved as an override for the next load: linked to a
 * record, the next load links that name in its other documents too, where
 * the names rung would otherwise ask a person (contract 4.22.0, an alias the
 * backend derives from the resolve), and Not
 * in data is for this document only. An approval of
 * a held claim is written to the current load at once, by a job of its own:
 * its card says it is being written, or what it waits behind when another
 * job is running, then the claim is a fact and the card goes, or the card
 * says why the load kept it held. One the engine holds for a name the load
 * linked on less than a name (holdingEnds) is the exception: no approval
 * writes it before that name is settled, which only a later load reads, so
 * its card promises the first load after that, and offers no approval a
 * load is sure to refuse once one is saved. A chosen value goes the same way: the job
 * sends the load its decisions, the card says so, and the value shows
 * wherever the page reads it, with no reload. A value held back as unsure is
 * a value like any other: approved as read, or another typed in its place. A
 * held claim or value can be rejected
 * instead: that only saves the person's word, and the page that lists the
 * card leaves it out from then on (`unrejected`). On the review queue each
 * decision says how its card was drawn (`drawn`), and the queue hears of it
 * once it is saved (`onSettled`).
 */
export function SettleReview({
  review,
  load,
  link,
  naming,
  decisions,
  drawn,
  compact,
  onSettled,
}: {
  review: Settleable & { reason: string };
  load?: FoundryLoad;
  link: (path: string) => string;
  // The rules of the page's version: which links hold one value.
  naming: Naming;
  // The decisions of this review the page holds already (the review walk's,
  // read by id and at its places), read in place of every decision of the
  // ontology; unset, the card reads them all.
  decisions?: HeldDecisions;
  drawn?: ReviewDrawn;
  // A spot check's: Reject and Approve alike in one row, as Wrong and
  // Right are, without the notes on what each does.
  compact?: boolean;
  onSettled?: () => void;
}) {
  const { id: ws, role } = useWorkspace();
  const { id: o, ontology } = useOntology();
  const qc = useQueryClient();
  const listed = useQuery({
    ...reviewQueries.list(ws, o),
    enabled: !decisions,
  });
  // The decision saved here, until the page's decisions hold it.
  const [savedHere, setSavedHere] = useState<FoundryReviewDecision>();
  const query = {
    data: decisions
      ? [
          ...(savedHere && !decisions.list.some((d) => d.id === savedHere.id)
            ? [savedHere]
            : []),
          ...decisions.list,
        ]
      : listed.data,
    error: decisions ? null : listed.error,
  };
  const [choice, setChoice] = useState("");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const s = review.settle;
  const editable = !!load?.current;
  const held = s?.kind === "release" ? s : undefined;
  if (!s || s.kind === "stale")
    return (
      <>
        {review.candidates.length > 0 && (
          <p>
            Suggestions:{" "}
            <Candidates candidates={review.candidates} link={link} />
          </p>
        )}
        {s && canManage(role) && (
          <p className="on-muted">
            {editable
              ? "Load again to settle this review."
              : "Open the current load to settle this review."}
          </p>
        )}
      </>
    );
  const isProp = s.kind === "prop",
    isRelease = s.kind === "release",
    unsure = isProp ? s.held : undefined;
  // A value this load holds by a decision is no table's: its card offers
  // another choice, and says nothing of a table.
  const propType =
    isProp &&
    naming.types.get(s.type)?.props.find((p) => p.name === s.prop)?.type;
  const decided = query.data?.find((d) => matchesReview(d, s)),
    holds =
      isProp &&
      editable &&
      decided?.kind === "prop" &&
      holdsDecided(decided.value, s.table, propType || undefined);
  const table = isProp && s.table !== undefined && !holds;
  const field = !isProp
    ? "Link this name to"
    : holds
      ? "Choose another value"
      : table
        ? "Replace the table’s value with"
        : "Keep value";
  const choices = choicesOf(review, (c) => c.entity?.name ?? c.key);
  // What a card's own buttons send: Approve and Reject of a held claim or
  // value.
  const approval = choices.find((c) => c.kind === "approve"),
    rejection = choices.find((c) => c.kind === "reject");
  // The choice picked in the form, of a name or a value.
  const picked = isRelease ? undefined : choices.find((c) => c.id === choice);
  // Also when the version isn't known: a card promises no edge it can't.
  const single = isRelease && (!naming.version || naming.oneValued.has(s.link));
  // A claim held as conflicting with what its link holds, where the version
  // says the link holds many values: a property of the fact differs from the
  // one the graph holds, which no approval changes (contract 4.14.0), so
  // nothing settles it here. Where the version isn't known the backend,
  // which reads it, decides.
  const fixed = isRelease && !!s.conflict && !single;
  // The names of the claim the load linked on less than a name that hold it
  // in this load, in the order the engine refuses them.
  const unsettled = isRelease ? holdingEnds(s.unsettled, single) : [];
  const approved = isRelease
    ? approvalOf(query.data ?? [], s, editable)
    : undefined;
  const saved = approved?.saved ?? query.data?.find((d) => matchesReview(d, s));
  const moved = !!approved?.moved;
  // An approval of this claim a person took back from this load (contract
  // 4.16.0): the claim is held again, and approving it saves a new one.
  const withdrawn =
    isRelease && editable && !saved
      ? takenBackOf(query.data ?? [], s)
      : undefined;
  // What the current load made of a saved approval: nothing yet when its
  // list doesn't hold it (saved while another load was current), and
  // nothing to write when it found no claim at the approval's place. Either
  // way approving this card binds it to this load's review, at once. So
  // does approving one whose job failed before saying what became of it.
  const applied = isRelease && editable ? saved?.applied : undefined,
    unread = isRelease && editable && !!saved && !applied,
    missed = applied?.status === "missed",
    retry = applied?.status === "unconfirmed";
  // Approve where a card could be approved now, or, held for a name, where
  // that saves an approval of what it says for a later load: none is saved,
  // or the one saved approved what it said before. Not where a load refused
  // it, whatever the reason: sent again to the same load it is refused
  // again. A `conflict` refusal of a link that holds one value by an engine
  // before contract 4.14.0 is the one exception, and the card can't tell it
  // from a later one (a property of the fact differs, or a load built before
  // statements were kept wrote the link), which nothing approved here
  // changes; the next load sends every approval again and writes the first,
  // and the card says so (refusalText). Reject on any held claim that isn't
  // being written or written: its job may have sent it. Neither until the
  // saved decisions are read: one may be a rejection of this claim, which
  // an approval would replace, or the approval it has.
  // A rejection saved: pages that list the claim or value leave it out, but
  // the review queue keeps a card decided on it in place, saying so.
  const rejected = !!rejectionOf(query.data ?? [], s);
  const approves =
      isRelease &&
      !!query.data &&
      !rejected &&
      !fixed &&
      !s.differs &&
      (!saved || moved || (!unsettled.length && (unread || missed || retry))),
    rejects =
      isRelease &&
      !!query.data &&
      !rejected &&
      !fixed &&
      applied?.status !== "pending" &&
      applied?.status !== "written";
  // Why the load holds a saved approval, where a name may: its word, or
  // where it gave none, the way the engine refuses the claim's names first.
  // The card names, and links to, the names linked that way, and every
  // other name that holds the claim: each is settled before a load writes it.
  const heldFor =
      !editable || !saved || moved || applied?.status === "written"
        ? undefined
        : applied?.status === "refused"
          ? applied.reason
          : unsettled[0]?.by,
    heldBy =
      isRelease && isWeakLink(heldFor)
        ? (s.unsettled ?? []).filter(
            (u) => u.by === heldFor || unsettled.includes(u),
          )
        : [];
  const save = async (choice: FoundryReviewChoice) => {
    if (pending) return;
    setPending(true);
    setError("");
    try {
      const saved = await settleReview(ws, o, s.reviewId, {
        decision: choice,
        ...(drawn ? { drawn } : {}),
      });
      onSettled?.();
      if (decisions) {
        setSavedHere(saved.decision);
        decisions.onSaved(saved.decision);
      } else
        await qc.invalidateQueries({
          queryKey: reviewQueries.list(ws, o).queryKey,
        });
    } catch (e) {
      setError(errorText(e));
    } finally {
      setPending(false);
    }
  };
  return (
    <div className="on-stack">
      {isRelease && !fixed && (
        <ClaimWritten
          settle={s}
          single={single}
          holding={unsettled}
          link={link}
        />
      )}
      {fixed && (
        <p role="note">
          It conflicts with a property of a fact the graph holds of this link,
          which no approval changes.
        </p>
      )}
      {!isProp && !isRelease && review.candidates.length > 0 && (
        <p>
          {isUndoableLink(review.reason) ? "Linked to:" : "Suggestions only:"}{" "}
          <Candidates candidates={review.candidates} link={link} />
          <span className="on-muted"> · for the name “{s.normName}”</span>
        </p>
      )}
      {isProp && unsure && (
        <p>
          {decided ? "The document gives" : "Approving sets"}{" "}
          <code>{s.prop}</code> of{" "}
          <Link to={link(paths.entity(o, unsure.entity.id))}>
            {unsure.entity.name}
          </Link>
          {decided ? " as " : " to "}
          <strong>{propValueText(s.values[0]!.value)}</strong>.
          {table && (
            <>
              {" "}
              The graph holds <strong>{valueText(s.table)}</strong> now
              {decided ? "" : ", which it replaces"}.
            </>
          )}
        </p>
      )}
      {isProp && !unsure && table && (
        <p>
          The table’s value, <strong>{valueText(s.table)}</strong>, is kept.
          Documents state another:
        </p>
      )}
      {isProp && !unsure && (
        <ul className="ex-evidence-list" aria-label="Conflicting values">
          {s.values.map((v, i) => (
            <li key={i}>
              <strong>{propValueText(v.value)}</strong>
              {" · "}
              <Link to={link(paths.document(o, v.documentId, "review", v))}>
                “{v.quote}”
              </Link>
            </li>
          ))}
        </ul>
      )}
      {!editable && (
        <p className="on-muted">Open the current load to settle this review.</p>
      )}
      {rejected && (
        <p role="status">
          Rejected: nothing is written, and it stays out of Needs review and
          Review until the decision is removed.
        </p>
      )}
      {moved && (
        <p role="status">
          This claim reads differently from what was approved, so it stays held.
          Read it again before approving it.
        </p>
      )}
      {withdrawn && (
        <p role="status">
          {takenBack(withdrawn.applied).label}.{" "}
          {takenBack(withdrawn.applied).text}
        </p>
      )}
      {saved && !moved && (
        <p role="status">
          {!editable
            ? "A decision is saved for this review."
            : isRelease
              ? applied?.status === "pending"
                ? unsettled.length
                  ? `Approved. This load keeps it held until ${unsettled.length > 1 ? "those names are" : "that name is"} settled, then writes it.`
                  : waitingText(ontology.activeJob?.kind)
                : applied?.status === "written"
                  ? "Approved, and written to this load."
                  : applied?.status === "refused"
                    ? `Approved, and this load kept it held. ${refusalText(applied.reason, heldBy)}`
                    : unsettled[0]
                      ? `An approval of this is saved, and the claim stays held. ${refusalText(unsettled[0].by, heldBy)}`
                      : retry
                        ? "Approved, but the job that writes it failed before it said whether this was written. Approve it again to finish."
                        : unread
                          ? "An approval of this is saved, and this load hasn’t read it. Approve it to write it now."
                          : missed
                            ? "An approval of this is saved, and it found no claim at its place in this load. Approve it to write it now."
                            : "This load read the approval, and the claim stays held: a name in it isn’t in your data or matches a row only loosely, the sentence is read more than one way, it conflicts with what the graph holds, it would break a rule, or checking that took more reading than a load allows. If it no longer stands, remove the decision on the document’s page."
              : saved.kind === "prop"
                ? decidedText(
                    saved.applied,
                    propValueText(saved.value),
                    ontology.activeJob?.kind,
                    saved.value.null !== undefined
                      ? s.kind === "prop" && s.table === undefined
                      : holds,
                  )
                : ((editable &&
                    resolvedText(saved.applied, ontology.activeJob?.kind)) ??
                  // An entity's page has the load before the loads list, so
                  // without its date: no telling then whether it read this.
                  (!load?.createdAt
                    ? "A decision is saved for this review."
                    : loadRead(saved, load.createdAt)
                      ? "This load read the saved decision, and the review is still open: what it chose isn’t in this load. Choose again or remove the decision."
                      : "Decision saved. The next load applies it."))}
          {held && heldBy.length > 0 && (
            <NameReviews ends={heldBy} docId={held.docId} link={link} />
          )}
        </p>
      )}
      {canManage(role) && editable && (approves || rejects) && (
        <div className="on-stack">
          {approves && !compact && (
            <p className="on-muted">
              On your word, from this sentence alone.{" "}
              {unsettled.length
                ? `This load keeps it held until ${unsettled.length > 1 ? "those names are" : "that name is"} settled, then writes it.`
                : "It’s written to this load at once."}{" "}
              Later loads read the approval too, and each says what it made of
              it.
            </p>
          )}
          {(error || query.error) && (
            <p role="alert" className="hf-form-error">
              {error || errorText(query.error)}
            </p>
          )}
          <div className={compact ? "rq-verdict" : "hf-form-actions"}>
            {rejects && (
              <Button
                size="sm"
                variant={compact ? undefined : "ghost"}
                disabled={pending}
                onClick={() => void (rejection && save(rejection.decision))}
              >
                Reject
              </Button>
            )}
            {approves && (
              <Button
                size="sm"
                disabled={pending}
                pending={pending}
                onClick={() => void (approval && save(approval.decision))}
              >
                Approve
              </Button>
            )}
          </div>
          {rejects && !compact && REJECT_NOTE}
        </div>
      )}
      {canManage(role) && editable && unsure && query.data && !rejected && (
        <div className="on-stack">
          <p className="on-muted">
            Your value goes to this load at once, and later loads read it too. A
            document dated after your decision still wins.
          </p>
          {error && (
            <p role="alert" className="hf-form-error">
              {error}
            </p>
          )}
          <div className="hf-form-actions">
            {/* Not while a decision sets the property: that is removed first. */}
            {!decided && (
              <Button
                size="sm"
                variant="ghost"
                disabled={pending}
                onClick={() => void (rejection && save(rejection.decision))}
              >
                Reject
              </Button>
            )}
            <Button
              size="sm"
              disabled={pending}
              pending={pending}
              onClick={() => void (approval && save(approval.decision))}
            >
              Approve
            </Button>
          </div>
          {!decided && REJECT_NOTE}
          <EnterValue
            type={propType || undefined}
            disabled={pending}
            onEnter={(value) => void save({ prop: value })}
          />
        </div>
      )}
      {canManage(role) && editable && !isRelease && !unsure && (
        <form
          className="on-stack"
          onSubmit={async (e) => {
            e.preventDefault();
            if (!picked || pending) return;
            await save(picked.decision);
          }}
        >
          <label className="hf-field">
            <span>{field}</span>
            <Select
              label={field}
              value={choice}
              disabled={pending}
              onChange={setChoice}
              options={choices.map((c) => ({ value: c.id, label: c.label }))}
            />
          </label>
          <p className="on-muted">
            {isProp
              ? `${
                  table
                    ? "A chosen value replaces the table’s in this load and every later one, even after the table changes. "
                    : ""
                }It’s sent to this load at once, and later loads read it too. A document dated after your decision still wins.`
              : isUndoableLink(review.reason)
                ? // This load links the name already: the engine keeps that
                  // link in place, and the next load reads the choice.
                  "This load keeps its link; a choice here, or Undo link, applies from the next load. A record chosen links this name in other documents too, where nothing else links it."
                : picked?.kind === "link"
                  ? `Links this name to ${picked.label} here and in other documents where nothing else links that name: in this load at once, and in later loads.`
                  : picked?.kind === "not_in_data" && s.kind === "resolve"
                    ? `${notInDataText(s.normName, s.type)} This applies to this load at once, and to later loads.`
                    : `A record chosen links this name here and in other documents where nothing else links it; ${s.kind === "resolve" ? `“Not ${aType(s.type)} we have”` : "saying it is none"} is for this document only. Either applies to this load at once, and to later loads.`}
          </p>
          {(error || query.error) && (
            <p role="alert" className="hf-form-error">
              {error || errorText(query.error)}
            </p>
          )}
          <div className="hf-form-actions">
            {isUndoableLink(review.reason) && (
              <Button
                size="sm"
                disabled={pending}
                pending={pending}
                onClick={() => void save({ resolve: { notInData: true } })}
              >
                Undo link
              </Button>
            )}
            <Button
              type="submit"
              size="sm"
              disabled={!picked || pending}
              pending={pending}
            >
              Settle review
            </Button>
          </div>
        </form>
      )}
    </div>
  );
}

/**
 * Whether removing `d` takes an approval back from the current load, as the
 * backend says by its one rule (`applied.takesBack`: the load may have
 * written it, its job in flight included). The backend then sends that load
 * a withdraw; one never written is only dropped.
 */
const takesBack = (d: FoundryReviewDecision) =>
  d.kind === "release" && !!d.applied?.takesBack;

/**
 * A saved value's line: what the current load made of it, where it says
 * (FoundryReviewDecision.applied). The load says only that it was sent it.
 */
const chosenLine = (
  d: Extract<ReviewDecision, { kind: "prop" }> & FoundryReviewDecision,
) => {
  const line = `${d.type} · ${d.prop}: ${propValueText(d.value)}`;
  switch (d.applied?.status) {
    case "pending":
      return `${line} · being sent to this load`;
    case "applied":
      return `${line} · sent to this load`;
    case "unconfirmed":
      return `${line} · not confirmed as sent to this load`;
    default:
      return line;
  }
};

/**
 * A saved name's line: what the current load made of it on its document,
 * where it says (FoundryReviewDecision.applied, contract 4.22.0).
 */
const linkedLine = (
  d: Extract<ReviewDecision, { kind: "resolve" }> & FoundryReviewDecision,
) => {
  const line = `${d.type} · ${d.normName} → ${d.entityKey ?? `not ${aType(d.type)} we have`}`;
  switch (d.applied?.status) {
    case "pending":
      return `${line} · being linked in this load`;
    case "written":
      return d.applied.reason === "not_asked"
        ? `${line} · settled in this load already`
        : `${line} · linked in this load`;
    case "refused":
      return d.applied.reason === "not_replayed"
        ? `${line} · not linked in this load, read before names could be applied at once`
        : `${line} · not linked in this load`;
    case "unconfirmed":
      return `${line} · not confirmed as linked in this load`;
    default:
      return line;
  }
};

// A saved approval, as what became of it reads.
const APPROVED: Record<ReleaseStatus, string> = {
  written: "Approved",
  unknown: "Approved",
  held: "Approved, not written",
  no_link:
    "Approved, no link written: a statement dated later, or a later approval, holds it",
};

/**
 * A saved approval's line: being written while its job has yet to run, else
 * what the page's reads say became of it, which tell a statement kept as
 * evidence alone from one that made a link. Where the reads don't say, the
 * load's word does: held when it refused it, and not confirmed when its job
 * failed before saying, which is no claim that it stays held.
 */
const approvedLine = (
  d: Extract<ReviewDecision, { kind: "release" }> & FoundryReviewDecision,
  read: ReleaseStatus,
) =>
  d.applied?.status === "pending"
    ? "Approved, being written"
    : read !== "unknown"
      ? APPROVED[read]
      : d.applied?.status === "refused"
        ? APPROVED.held
        : d.applied?.status === "unconfirmed"
          ? "Approved, not confirmed as written"
          : APPROVED.unknown;

/**
 * Saved overrides stay available to remove after their review disappears. An
 * approval the current load wrote is taken back from it at once (contract
 * 4.16.0): "Take back approval" removes it, the load's job takes back what it
 * wrote, the line says what became of that while the load is current, and
 * the claim's card is held again. Removing one the load never wrote sends
 * nothing.
 */
export function SavedDecisions({
  documentId,
  heldValues,
  quoteOf,
  statusOf,
  entity,
}:
  | {
      documentId: string;
      /** The document's reviews of held values, whose decisions it lists. */
      heldValues?: readonly Settle[];
      /** The text a release decision's place holds, if the page has it. */
      quoteOf?: (
        section: number,
        start: number,
        end: number,
      ) => string | undefined;
      /** What became of a release decision, if the page's reads say. */
      statusOf?: (
        d: Extract<ReviewDecision, { kind: "release" }>,
      ) => ReleaseStatus;
      entity?: never;
    }
  | {
      entity: { type: string; key: string };
      documentId?: never;
      heldValues?: never;
      quoteOf?: never;
      statusOf?: never;
    }) {
  const { id: ws, role } = useWorkspace(),
    { id: o } = useOntology();
  const qc = useQueryClient();
  const query = useQuery(reviewQueries.list(ws, o));
  const [pending, setPending] = useState("");
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const relevant = (d: ReviewDecision) =>
    documentId
      ? d.kind === "prop"
        ? !!heldValues?.some((s) => matchesReview(d, s))
        : d.docId === documentId
      : entity &&
        (d.kind === "resolve" || d.kind === "prop") &&
        d.type === entity.type &&
        d.entityKey === entity.key;
  const own = query.data?.filter((d) => relevant(d)) || [];
  return (
    <div className="on-stack">
      {query.error && (
        <p role="alert" className="on-error-text">
          Couldn’t read saved decisions. {errorText(query.error)}
        </p>
      )}
      {own.length > 0 && (
        <>
          <h3>Saved decisions</h3>
          <ul className="dc-doc-list" aria-label="Saved decisions">
            {own.map((d) => (
              <li key={d.id} className="dc-review">
                <p>
                  {d.kind === "release" ||
                  d.kind === "reject" ||
                  d.kind === "withdraw"
                    ? `${d.kind === "reject" ? "Rejected" : d.kind === "withdraw" ? takenBack(d.applied).label : approvedLine(d, statusOf?.(d) ?? "unknown")}: “${quoteOf?.(d.claimSection, d.claimStart, d.claimEnd) ?? `section ${d.claimSection + 1}`}”`
                    : d.kind === "resolve"
                      ? linkedLine(d)
                      : chosenLine(d)}
                </p>
                {d.kind === "withdraw" && takenBack(d.applied).text && (
                  <p className="on-muted">{takenBack(d.applied).text}</p>
                )}
                {canManage(role) && d.kind !== "withdraw" && (
                  <Button
                    size="sm"
                    disabled={!!pending}
                    pending={pending === d.id}
                    onClick={async () => {
                      setPending(d.id);
                      setError("");
                      setNotice("");
                      try {
                        try {
                          await deleteReviewDecision(ws, o, d.id);
                        } catch (e) {
                          if (!(e instanceof ApiError && e.status === 404))
                            throw e;
                        }
                        await qc.invalidateQueries({
                          queryKey: reviewQueries.list(ws, o).queryKey,
                        });
                        // A value, and an approval the load may have
                        // written, are taken back from the current load by a
                        // job: the ontology's live job is read again, and
                        // the page's reads follow when it ends.
                        if (d.kind === "prop" || takesBack(d))
                          await Promise.all(
                            [ontologyQueries.ontology, ontologyQueries.loads]
                              .map((q) => q(ws, o).queryKey)
                              .map((queryKey) =>
                                qc.invalidateQueries({ queryKey, exact: true }),
                              ),
                          );
                        setNotice(
                          d.kind === "prop"
                            ? "Decision removed. This load is taking the value back now; later loads won’t read it."
                            : d.kind === "reject"
                              ? "Decision removed. The review is listed again."
                              : d.kind === "release" &&
                                  d.applied?.status === "written"
                                ? "Taking the approval back from this load now. Its claim is held for review again once that’s done; later loads won’t read the approval."
                                : takesBack(d)
                                  ? "Decision removed. If this load wrote it, it’s being taken back now; later loads won’t read it."
                                  : d.kind === "release"
                                    ? "Decision removed. Nothing of it is in this load, and later loads won’t read it."
                                    : d.kind === "resolve" &&
                                        d.applied?.status === "written"
                                      ? "Decision removed. What it linked stays in this load; later loads won’t read it."
                                      : "Decision removed. Later loads won’t read it.",
                        );
                      } catch (e) {
                        setError(errorText(e));
                      } finally {
                        setPending("");
                      }
                    }}
                  >
                    {takesBack(d) ? "Take back approval" : "Remove decision"}
                  </Button>
                )}
              </li>
            ))}
          </ul>
          <p className="on-muted">
            An approval, a chosen value or a linked name applies to the current
            load at once, and taking an approval or a value back does too: a
            claim taken back is held for review again. A name a load read before
            names could be applied at once is linked by the next load. A
            rejected claim or value stays out of Needs review until its decision
            is removed.
          </p>
          <ButtonLink to={paths.loads(o)} size="sm">
            Loads
          </ButtonLink>
        </>
      )}
      {notice && <p role="status">{notice}</p>}
      {error && (
        <p role="alert" className="on-error-text">
          {error}
        </p>
      )}
    </div>
  );
}
