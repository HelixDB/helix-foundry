// One card of the review walkthrough (./walkthrough.tsx), and the parts every
// card of the Review page shares: its head, its evidence (the quote, its
// document and its section, first, before anything is said of it), a claim's
// line and the verifier's score. A walkthrough card asks one question, says
// what Founder suggests and what a choice does, then offers the choices, each
// a button that also has a key (./keys.ts). Members read it, settling nothing.
import "../explore/explore.css";
import {
  useEffect,
  useId,
  useRef,
  type ReactNode,
  type Ref,
  type RefObject,
} from "react";
import { Link } from "react-router-dom";
import type { DecisionApplied, FoundryPropValue } from "../../../shared/wfe";
import { sentence } from "../../api";
import {
  ArrowLeft,
  ArrowRight,
  CircleHelp,
  CornerDownLeft,
  MessageCircle,
  Undo2,
} from "lucide-react";
import { Button, IconButton, Tag, plural } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { useDocumentNames } from "../documents/documents-api";
import { evidenceShapeText, heldUnnamed, reviewCopy } from "../documents/model";
import { valueText, type Span } from "../explore/model";
import type { Naming } from "../explore/naming";
import { useOntology } from "../ontology/scope";
import {
  cardName,
  settleOf,
  statesScore,
  type Advice,
  type Decidable,
  type Effect,
} from "./advice";
import { notInDataText, type Choice, type ChoiceLayout } from "./choices";
import { EnterValue } from "./enter-value";
import type { KeyCommand } from "./keys";
import {
  holdingEnds,
  propValueText,
  resolvedText,
  type Statement,
} from "./model";
import { BAND_TEXT, bandOf, scoreText } from "./queue";
import { ClaimWritten } from "./settle";
import { FounderSuggestion, effectText } from "./suggestion";
import { rubber, springAt, swipeOutcome, velocity, type Sample } from "./swipe";
import type { Outcome } from "./walk";

export function CardHead({
  title,
  random,
}: {
  title: string;
  random?: boolean;
}) {
  return (
    <div className="rq-head">
      <h3>{title}</h3>
      {random && <Tag tone="accent">Random check</Tag>}
    </div>
  );
}

/**
 * Where a card's claim is, before anything is said of it: its quote, its
 * document and its section, linked to the document's review at the quote.
 */
export function Evidence({
  at,
  quote,
}: {
  at: Span & { documentId: string };
  quote: string;
}) {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology();
  const name = useDocumentNames(ws, "a document");
  const text = quote.trim();
  return (
    <div className="rq-evidence">
      {text ? <blockquote>“{text}”</blockquote> : null}
      <p>
        <Link to={paths.document(o, at.documentId, "review", at)}>
          {name(at.documentId)}
        </Link>{" "}
        · section {at.section + 1}
      </p>
    </div>
  );
}

/** What a claim states: its ends, as named, and its link. */
export function ClaimLine({
  from,
  link,
  to,
}: {
  from?: string;
  link: string;
  to?: string;
}) {
  return (
    <>
      <strong>{from ?? "…"}</strong> <span aria-label="to">→</span>{" "}
      <code>{link}</code> <span aria-label="to">→</span>{" "}
      <strong>{to ?? "…"}</strong>
    </>
  );
}
export const statementLine = (s: Statement, link: string) => (
  <ClaimLine from={s.subject.name} link={link} to={s.object.name} />
);

/** The verifier's score, after the evidence: what the model said. */
export function Score({ confidence }: { confidence?: number }) {
  return (
    <p className="rq-score on-muted">
      {confidence === undefined || bandOf(confidence) === "none"
        ? "The verifier gave it no score."
        : `Verifier score ${scoreText(confidence)} (${BAND_TEXT[bandOf(confidence)]}).`}
    </p>
  );
}

/**
 * How a held claim or value is stated, and, for one the checker scored
 * high but its part of the document doesn't name the end of (contract
 * 4.18.0), why it is held anyway: nothing for a shape or reason this site
 * doesn't know.
 */
export function HeldHow({
  review,
}: {
  review: {
    reason: string;
    candidates: readonly unknown[];
    confidence?: number;
    evidenceShape?: string;
  };
}) {
  // A sentence is how most claims are stated: saying so adds nothing.
  const shape =
    review.evidenceShape === "prose_sentence"
      ? undefined
      : evidenceShapeText(review.evidenceShape);
  const copy = reviewCopy(
    review.reason,
    review.candidates.length,
    review.confidence,
  );
  return (
    <>
      {heldUnnamed(review.reason, review.confidence) && (
        <p role="note">
          <strong>{copy.title}.</strong> {copy.text}
        </p>
      )}
      {shape && <p className="on-muted">How it’s stated: {shape}</p>}
    </>
  );
}

/**
 * A card in one line, as the rail, a batch's list and the load-changed
 * banner name it: a name and its type, a claim's ends and link, a value's
 * property and entity.
 *
 * @example
 * cardLine(nameCard); // "“Umbrella Holdings” · Customer"
 */
export function cardLine(card: Decidable): string {
  switch (card.kind) {
    case "name":
      return `“${cardName(card)}” · ${settleOf(card).type}`;
    case "claim": {
      const { statement: st, link } = settleOf(card);
      return `${st.subject.name} → ${link} → ${st.object.name}`;
    }
    case "value": {
      const s = settleOf(card);
      return `${s.prop} of ${s.held?.entity.name ?? card.review.candidates[0]?.entity?.name ?? s.type}`;
    }
  }
}

/** What a card is, in a word: its tag, and the rail's second line. */
export const KIND_TEXT: Record<Decidable["kind"], string> = {
  name: "Name",
  claim: "Held claim",
  value: "Value",
};

/**
 * What became of a card in this walk, said on it; for a name's choice, also
 * what the current load made of it once that is known (`applied`): linked
 * in place, or why not, the next load applying it.
 */
function OutcomeLine({
  outcome,
  applied,
  choices,
  coveredBy,
  decidedBy,
}: {
  outcome?: Outcome;
  applied?: DecisionApplied | null;
  choices: readonly Choice[];
  coveredBy?: string;
  decidedBy?: string;
}) {
  switch (outcome?.kind) {
    case undefined:
      return null;
    case "sending":
    case "saved":
    case "unconfirmed": {
      // The choice made: sent as it is, or saved as the backend keeps it.
      const chosen = choices.find((c) => {
        if (outcome.kind === "sending")
          return JSON.stringify(c.decision) === JSON.stringify(outcome.choice);
        const d = outcome.decision;
        switch (d.kind) {
          case "resolve":
            return (
              !!c.decision.resolve &&
              c.decision.resolve.entityKey === d.entityKey &&
              !!c.decision.resolve.notInData === !d.entityKey
            );
          case "prop":
            return JSON.stringify(c.decision.prop) === JSON.stringify(d.value);
          case "reject":
            return c.kind === "reject";
          default:
            return c.kind === "approve";
        }
      });
      const prop =
        outcome.kind === "sending"
          ? outcome.choice.prop
          : outcome.decision.kind === "prop"
            ? outcome.decision.value
            : undefined;
      // A value typed on the card is none of its choices.
      const label =
        chosen?.kind === "not_in_data"
          ? chosen.done
          : (chosen?.label ?? (prop && propValueText(prop)));
      if (outcome.kind === "unconfirmed")
        return (
          <p role="status" className="rv-outcome">
            Saved{label ? `: ${label}` : ""}, but the job that applies it failed
            before it said whether it did. Choose it again to finish.
          </p>
        );
      const inLoad =
        outcome.kind === "saved" &&
        outcome.decision.kind === "resolve" &&
        applied?.status !== "pending"
          ? resolvedText(applied)
          : undefined;
      return (
        <p role="status" className="rv-outcome">
          {outcome.kind === "sending" ? "Saving" : "Saved"}
          {label ? `: ${label}` : ""}.{inLoad ? ` ${inLoad}` : ""} Undo with Z
          while it’s your last choice.
        </p>
      );
    }
    case "refused":
      return (
        <p role="alert" className="hf-form-error">
          Couldn’t save it. {sentence(outcome.message)}
          {outcome.retry ? " Choose again." : ""}
        </p>
      );
    case "skipped":
      return (
        <p role="status" className="rv-outcome">
          Skipped. Choose now, or come back to it at the end.
        </p>
      );
    case "covered":
      return (
        <p role="status" className="rv-outcome">
          Settled by your link{coveredBy ? ` ${coveredBy}` : ""}: the load links
          this name in every document asking about it.
        </p>
      );
    case "elsewhere":
      return (
        <p role="status" className="rv-outcome">
          {decidedBy
            ? `Decided by ${decidedBy}. Their choice stands; yours wasn’t saved.`
            : "Decided by someone else meanwhile."}
        </p>
      );
    case "taken_back":
      return (
        <p role="status" className="rv-outcome">
          Link taken back. This load keeps it; the next load asks about this
          name again.
        </p>
      );
  }
}

// Where a touch on the card isn't a swipe: its controls and links, and a
// text selection's handles.
const NOT_A_SWIPE = "a,button,input,select,textarea,label,[role=button]";

/**
 * A finger moves the card sideways (touch only; the CSS gives it
 * `touch-action: pan-y`, so the page still scrolls): it follows 1:1, its
 * opacity with the distance. Released, momentum and position decide: past
 * half its width to the left it leaves at the finger's speed and the walk
 * skips (`onSkip`); to the right it goes back (`onBack`) while `canBack`,
 * else it rubber-bands; short of half it springs back. Never a decision:
 * those stay on buttons and keys. Under reduced motion the card follows the
 * finger still, and a release dissolves.
 */
function useCardSwipe(
  ref: RefObject<HTMLElement | null>,
  {
    canBack,
    onSkip,
    onBack,
  }: {
    canBack: boolean;
    onSkip: () => void;
    onBack: () => void;
  },
) {
  const latest = useRef({ canBack, onSkip, onBack });
  latest.current = { canBack, onSkip, onBack };
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    let drag:
        | { id: number; x0: number; width: number; samples: Sample[] }
        | undefined,
      x = 0,
      frame = 0,
      disposed = false,
      leave: Animation | undefined;
    const show = (at: number, width: number) => {
      x = at;
      el.style.translate = at ? `${at}px 0` : "";
      el.style.opacity = at ? `${Math.max(0, 1 - Math.abs(at) / width)}` : "";
    };
    const still = () => matchMedia("(prefers-reduced-motion: reduce)").matches;
    const down = (e: PointerEvent) => {
      const selection = getSelection();
      if (
        e.pointerType !== "touch" ||
        drag ||
        (e.target as Element).closest(NOT_A_SWIPE) ||
        (selection && !selection.isCollapsed)
      )
        return;
      // Caught mid-flight: it goes on from where it is.
      cancelAnimationFrame(frame);
      el.getAnimations().forEach((a) => a.cancel());
      drag = {
        id: e.pointerId,
        x0: e.clientX - x,
        width: el.offsetWidth,
        samples: [{ x: e.clientX, t: e.timeStamp }],
      };
    };
    const move = (e: PointerEvent) => {
      if (e.pointerId !== drag?.id) return;
      const selection = getSelection();
      if (selection && !selection.isCollapsed) return end(e, true);
      if (!el.hasPointerCapture(e.pointerId)) el.setPointerCapture(e.pointerId);
      drag.samples.push({ x: e.clientX, t: e.timeStamp });
      const at = e.clientX - drag.x0;
      show(
        at > 0 && !latest.current.canBack ? rubber(at, drag.width) : at,
        drag.width,
      );
    };
    const end = (e: PointerEvent, cancelled = false) => {
      if (e.pointerId !== drag?.id) return;
      const { width, samples } = drag;
      drag = undefined;
      const v = cancelled ? 0 : velocity(samples, e.timeStamp),
        { canBack, onSkip, onBack } = latest.current,
        to = cancelled ? "rest" : swipeOutcome(x, v, width, canBack);
      // A drag isn't a click: the click its lift may send (in the same task,
      // if at all) is swallowed, and only that one. A cancelled drag sends
      // none, nor does a touch that moved on most browsers.
      if (
        !cancelled &&
        Math.abs(samples[samples.length - 1]!.x - samples[0]!.x) > 6
      ) {
        const swallow = (c: MouseEvent) => c.stopPropagation();
        el.addEventListener("click", swallow, { capture: true, once: true });
        setTimeout(() => el.removeEventListener("click", swallow, true));
      }
      if (to === "rest") {
        if (!x) return;
        if (still()) {
          el.animate(
            { opacity: [getComputedStyle(el).opacity, "0", "1"] },
            150,
          );
          show(0, width);
          return;
        }
        const from = x,
          start = performance.now();
        const step = (now: number) => {
          const t = (now - start) / 1000,
            at = springAt(from, v, t);
          if (Math.abs(at) < 0.5 && t > 0.1) return show(0, width);
          show(at, width);
          frame = requestAnimationFrame(step);
        };
        frame = requestAnimationFrame(step);
        return;
      }
      // It leaves at the finger's speed (at least a brisk one), gone as it
      // travels its own width; then the walk moves.
      const sign = to === "skip" ? -1 : 1,
        speed = Math.max(Math.abs(v), 1200),
        left = Math.max(0, width - Math.abs(x));
      // Leaving, it takes no taps; and if the walk moves first (a key, a
      // read of the cards), it was never the walk's to move.
      el.inert = true;
      leave = still()
        ? el.animate({ opacity: [el.style.opacity || "1", "0"] }, 75)
        : el.animate(
            {
              translate: [`${x}px 0`, `${sign * width}px 0`],
              opacity: [el.style.opacity || "1", "0"],
            },
            { duration: (left / speed) * 1000, easing: "linear" },
          );
      const leaving = leave;
      leaving.onfinish = () => {
        if (disposed || !el.isConnected) return;
        el.style.opacity = "0";
        (to === "skip" ? onSkip : onBack)();
        // The walk shows another card in its place; if this one stays, it
        // comes back.
        requestAnimationFrame(() => {
          if (disposed || !el.isConnected) return;
          leaving.cancel();
          el.inert = false;
          show(0, width);
        });
      };
    };
    const cancel = (e: PointerEvent) => end(e, true);
    el.addEventListener("pointerdown", down);
    el.addEventListener("pointermove", move);
    el.addEventListener("pointerup", end);
    el.addEventListener("pointercancel", cancel);
    return () => {
      disposed = true;
      cancelAnimationFrame(frame);
      leave?.cancel();
      el.removeEventListener("pointerdown", down);
      el.removeEventListener("pointermove", move);
      el.removeEventListener("pointerup", end);
      el.removeEventListener("pointercancel", cancel);
    };
  }, [ref]);
}

/** A key's hint beside its button, hidden from screen readers (aria-keyshortcuts says it). */
const Kbd = ({ children }: { children: ReactNode }) => (
  <kbd aria-hidden>{children}</kbd>
);

/**
 * One card of the walkthrough: the question, the evidence, what the card
 * concerns, Founder's suggestion and what a choice does (`effect`), what
 * became of it (`outcome`), then its choices as `layout` lays them out: the
 * suggested one first, as the primary button (Enter), then the others, each
 * with its key (`onChoose`). Under them Back, Skip and Undo, then Accept
 * all like this (`batch`, the cards it takes), Ask Founder (`founder`) and
 * the shortcuts, each a command the walkthrough also takes from a key
 * (`onCommand`). `readOnly` (a member, or a load that isn't current)
 * shows the card without its choices, its reading keys (Back, Next, Ask
 * Founder, the shortcuts) still working; a card decided in this walk shows
 * what became of it instead.
 */
export function ReviewCard({
  card,
  advice,
  choices,
  layout,
  effect,
  outcome,
  applied,
  coveredBy,
  decidedBy,
  readOnly,
  batch,
  founder,
  naming,
  position,
  canBack,
  headingRef,
  onCommand,
  onChoose,
  onEnter,
}: {
  card: Decidable;
  advice: Advice;
  choices: readonly Choice[];
  layout: ChoiceLayout;
  effect: Effect | null;
  outcome?: Outcome;
  // What the current load made of the saved decision, as last read.
  applied?: DecisionApplied | null;
  coveredBy?: string;
  // Who decided the card first, when the backend refused this walk's choice
  // for it.
  decidedBy?: string;
  readOnly: boolean;
  batch: number;
  founder: boolean;
  naming: Naming;
  // Where the card is in the walk ("Card 13 of 400"), said with its
  // heading when the walk moves the focus to it.
  position: string;
  // Whether the walk has a card to go back to (a swipe to the right).
  canBack: boolean;
  headingRef: Ref<HTMLHeadingElement>;
  onCommand: (c: KeyCommand) => void;
  onChoose: (c: Choice) => void;
  // A value typed in place of a held one.
  onEnter: (value: FoundryPropValue) => void;
}) {
  const { id: ws } = useWorkspace(),
    { id: o } = useOntology();
  const docName = useDocumentNames(ws, "A document");
  const open =
    !outcome ||
    outcome.kind === "refused" ||
    outcome.kind === "skipped" ||
    outcome.kind === "unconfirmed";
  // A value held back as unsure, and whose it is.
  const value = card.kind === "value" ? settleOf(card) : undefined,
    held = value?.held && { ...value, ...value.held };
  // What marking the name as none of its type's records does, said under
  // the choices and by the button that offers it.
  const noneId = useId();
  const none =
    card.kind === "name" && choices.some((c) => c.kind === "not_in_data")
      ? notInDataText(cardName(card), settleOf(card).type)
      : undefined;
  const describe = (c: Choice | undefined) =>
    none && c?.kind === "not_in_data"
      ? { title: none, "aria-describedby": noneId }
      : {};
  // A card's key may hold spaces and quotes (a name's is JSON), no IDREF.
  const headingId = useId(),
    positionId = useId();
  const article = useRef<HTMLElement>(null);
  useCardSwipe(article, {
    canBack,
    onSkip: () => onCommand({ kind: "skip" }),
    onBack: () => onCommand({ kind: "back" }),
  });
  return (
    <article ref={article} className="rv-card" aria-labelledby={headingId}>
      <header className="rv-card-head">
        <Tag>{KIND_TEXT[card.kind]}</Tag>
        <h2
          id={headingId}
          ref={headingRef}
          tabIndex={-1}
          aria-describedby={positionId}
        >
          {card.kind === "name"
            ? `${docName(card.review.documentId)} names “${cardName(card)}”. Which ${settleOf(card).type} is it?`
            : card.kind === "claim"
              ? `Is this right: ${cardLine(card)}?`
              : held
                ? `Is ${propValueText(held.values[0]!.value)} the ${held.prop} of ${held.entity.name}?`
                : `Which ${settleOf(card).prop} of ${card.review.candidates[0]?.entity?.name ?? `this ${settleOf(card).type}`} is right?`}
        </h2>
        <span id={positionId} className="hf-sr-only">
          {position}
        </span>
      </header>
      <Evidence at={card.review} quote={card.review.quote} />
      {card.kind === "name" && card.held.length > 0 && (
        <p className="rv-card-body">
          {`${plural(card.held.length, "held claim")} ${card.held.length > 1 ? "wait" : "waits"} on it, next.`}
        </p>
      )}
      {held?.table !== undefined && (
        <p className="rv-card-body">
          The graph holds {valueText(held.table)} now, which a value chosen here
          replaces.
        </p>
      )}
      {card.kind === "value" && !held && (
        <div className="rv-card-body">
          {settleOf(card).table !== undefined && (
            <p>The table holds another value; documents state these:</p>
          )}
          <ul className="ex-evidence-list" aria-label="Conflicting values">
            {settleOf(card).values.map((v, i) => (
              <li key={i}>
                <strong>{propValueText(v.value)}</strong>
                {" · "}
                <Link to={paths.document(o, v.documentId, "review", v)}>
                  “{v.quote}”
                </Link>
              </li>
            ))}
          </ul>
          <HeldHow review={card.review} />
        </div>
      )}
      <FounderSuggestion
        advice={advice}
        effect={
          [
            effect && effectText(effect),
            card.kind === "name" &&
              card.blocked > 0 &&
              `Settling it writes ${plural(card.blocked, "fact")} the load holds back for it.`,
          ]
            .filter(Boolean)
            .join(" ") || null
        }
        label={layout.primary?.label}
      />
      <OutcomeLine
        outcome={outcome}
        applied={applied}
        choices={choices}
        coveredBy={coveredBy}
        decidedBy={decidedBy}
      />
      {!readOnly && open && (
        <ul className="rv-choices" aria-label="Choices">
          {layout.primary && (
            <li>
              <Button
                variant="primary"
                aria-keyshortcuts="Enter"
                {...describe(layout.primary)}
                onClick={() => onCommand({ kind: "accept" })}
              >
                {layout.primary.kind === "link"
                  ? `Link to ${layout.primary.label}`
                  : layout.primary.kind === "value"
                    ? `Use ${layout.primary.label}`
                    : layout.primary.label}{" "}
                <Kbd>
                  <CornerDownLeft size={12} />
                </Kbd>
              </Button>
            </li>
          )}
          {layout.rest.map(({ choice, key }) => (
            <li key={choice.id}>
              <Button
                aria-keyshortcuts={key}
                {...describe(choice)}
                onClick={() => onChoose(choice)}
              >
                {key && <Kbd>{key}</Kbd>} {choice.label}
              </Button>
            </li>
          ))}
        </ul>
      )}
      {!readOnly && open && held && (
        <EnterValue
          type={
            naming.types.get(held.type)?.props.find((p) => p.name === held.prop)
              ?.type
          }
          onEnter={onEnter}
        />
      )}
      {!readOnly && open && none && (
        <p id={noneId} className="on-muted rv-none">
          {none}
        </p>
      )}
      {/* What a held claim's approval writes, its score and how it's
          stated, after its choices: the suggestion says why already, and a
          phone shows the choice without scrolling. */}
      {card.kind === "claim" && (
        <div className="rv-card-body rv-card-detail">
          <ClaimWritten
            settle={settleOf(card)}
            single={
              !naming.version || naming.oneValued.has(settleOf(card).link)
            }
            holding={holdingEnds(
              settleOf(card).unsettled,
              !naming.version || naming.oneValued.has(settleOf(card).link),
            )}
            link={(path) => path}
          />
          {!statesScore(advice) && (
            <Score confidence={card.review.confidence} />
          )}
          <HeldHow review={card.review} />
        </div>
      )}
      {held && (
        <div className="rv-card-body rv-card-detail">
          <Score confidence={card.review.confidence} />
          <HeldHow review={card.review} />
        </div>
      )}
      <div className="rv-nav">
        <div className="rv-nav-side">
          <Button
            size="sm"
            variant="ghost"
            aria-keyshortcuts="ArrowLeft"
            onClick={() => onCommand({ kind: "back" })}
          >
            <ArrowLeft size={14} aria-hidden /> Back
          </Button>
          <Button
            size="sm"
            variant="ghost"
            aria-keyshortcuts="S"
            onClick={() => onCommand({ kind: "skip" })}
          >
            {open && !readOnly ? "Skip" : "Next"}{" "}
            <ArrowRight size={14} aria-hidden />
          </Button>
          {!readOnly && (
            <Button
              size="sm"
              variant="ghost"
              aria-keyshortcuts="Z"
              onClick={() => onCommand({ kind: "undo" })}
            >
              <Undo2 size={14} aria-hidden /> Undo
            </Button>
          )}
        </div>
        <div className="rv-nav-side">
          {!readOnly && batch > 1 && open && (
            <Button
              size="sm"
              aria-keyshortcuts="G"
              onClick={() => onCommand({ kind: "batch" })}
            >
              Accept all like this ({batch}) <Kbd>G</Kbd>
            </Button>
          )}
          {founder && (
            <Button
              size="sm"
              variant="ghost"
              aria-keyshortcuts="F"
              onClick={() => onCommand({ kind: "founder" })}
            >
              <MessageCircle size={14} aria-hidden /> Ask Founder
            </Button>
          )}
          <IconButton
            size="sm"
            label="Keyboard shortcuts"
            icon={CircleHelp}
            aria-keyshortcuts="Shift+?"
            onClick={() => onCommand({ kind: "help" })}
          />
        </div>
      </div>
    </article>
  );
}
