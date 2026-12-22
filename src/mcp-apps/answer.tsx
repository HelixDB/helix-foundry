import { Component, Fragment, type ReactNode } from "react";
import {
  Ban,
  Boxes,
  CircleAlert,
  ExternalLink,
  FileQuestion,
  Gauge,
  LoaderCircle,
  SearchX,
  type LucideIcon,
} from "lucide-react";
import { Button, RelativeTime, Tag, cx } from "../web/kit";
import {
  CANNOT_ANSWER_LABELS,
  answerView,
  budgetStop,
  notFoundIn,
  scopeTags,
  type AnswerPart,
} from "../web/areas/ontology/ask-model";
import type { AskScopeRecord } from "../shared/wfe";
import { drawable, placeVisuals } from "../web/areas/ontology/ask-visuals";
import { AskVisual } from "../web/areas/ontology/ask-visual";
import {
  citationLabel,
  citationLink,
  draftLink,
  missingTitle,
  type AnswerCard,
  type QuestionCard,
} from "./answer-model";

// The answer view: a Foundry question in a host's conversation, drawn as the
// Analyst draws it (ask.tsx's Answer) with its own components. Links open
// through the host (`open`), which may ask the user first: the view's frame
// can't navigate. Nothing a result holds renders as markup.

type Open = (url: string) => void;

/** A note in place of an answer, as the Analyst's callouts. */
function Note({
  icon: Icon,
  title,
  tone,
  live,
  children,
}: {
  icon: LucideIcon;
  title: ReactNode;
  tone?: "danger" | "muted";
  live?: boolean;
  children?: ReactNode;
}) {
  return (
    <div
      className={cx("on-card", tone && `is-${tone}`)}
      role={tone === "danger" ? "alert" : "status"}
    >
      <span className="on-card-icon" aria-hidden>
        <Icon size={16} className={live ? "hf-spin" : undefined} />
      </span>
      <div className="on-card-text">
        <strong>{title}</strong>
        {children && <p>{children}</p>}
      </div>
    </div>
  );
}

/** An answer: its text with citation chips, each visual after the block it follows. */
function Answered({
  card,
  result,
  open,
}: {
  card: QuestionCard;
  result: Extract<QuestionCard["view"], { kind: "answered" }>["result"];
  open: Open;
}) {
  const { blocks, sources } = answerView(
    result.answer.blocks,
    result.citations,
  );
  const shown = new Map(blocks.map((b) => [b.at, b]));
  const drawn = new Map(drawable(result).map((d) => [d.visual.evidence_id, d]));
  const placed = placeVisuals(
    (result.answer.visuals ?? []).map((visual) => ({ visual })),
    result.answer.blocks.length,
  );
  const byNumber = new Map(sources.map((s) => [s.n, s.citation]));
  const chip = (n: number, key: number) => {
    const target = byNumber.get(n)!.target,
      label = citationLabel(card, target),
      to = citationLink(card, target);
    return (
      <button
        key={key}
        type="button"
        className="ak-chip"
        aria-label={`Source ${n}: ${label}`}
        title={label}
        disabled={!to}
        onClick={() => to && open(to)}
      >
        {n}
      </button>
    );
  };
  const run = (parts: AnswerPart[]): ReactNode[] =>
    parts.map((p, i) =>
      "cite" in p ? (
        chip(p.cite, i)
      ) : (
        <span key={i}>
          {i > 0 && !/^[.,;:!?)’”]/.test(p.text) ? " " : ""}
          {p.text}
        </span>
      ),
    );
  const block = (i: number) => {
    const b = shown.get(i);
    return !b ? null : b.kind === "para" ? (
      <p key={`b${i}`}>{run(b.parts)}</p>
    ) : (
      <ul key={`b${i}`}>
        {b.items.map((item, j) => (
          <li key={j}>{run(item)}</li>
        ))}
      </ul>
    );
  };
  const visuals = (after: (typeof placed)[number]) =>
    after.map(({ visual }) => {
      const d = drawn.get(visual.evidence_id);
      return d ? (
        <AskVisual
          key={visual.evidence_id}
          output={d.output}
          query={d.query}
          hint={visual}
          // An entity's page needs its version's keys: the card names it
          // only.
          href={() => undefined}
        />
      ) : null;
    });
  if (!card.compact)
    return (
      <section className="ak-answer" aria-label="Answer">
        {placed.map((after, i) => (
          <Fragment key={i}>
            {block(i)}
            {visuals(after)}
          </Fragment>
        ))}
      </section>
    );
  // Compact: the first block, the result, with its chips; the rest of the
  // answer and its visuals folded away, then its sources as a list.
  const lead = blocks[0]?.at ?? 0,
    folded = placed
      .flatMap((after, i) => [
        ...(i === lead ? [] : [block(i)]),
        ...visuals(after),
      ])
      .filter(Boolean);
  return (
    <section className="ak-answer" aria-label="Answer">
      {block(lead)}
      {folded.length > 0 && (
        <details className="mx-more">
          <summary>Show full answer</summary>
          {folded}
        </details>
      )}
      {sources.length > 0 && (
        <details className="mx-more">
          <summary>Sources ({sources.length})</summary>
          <ol className="mx-sources">
            {sources.map(({ n, citation }) => (
              <li key={n}>
                {chip(n, n)} {citationLabel(card, citation.target)}
              </li>
            ))}
          </ol>
        </details>
      )}
    </section>
  );
}

/**
 * Where a question of a version with subgraphs read, under its outcome, as
 * the Analyst's Tags say it: each subgraph it read, Widened once it widened,
 * or All subgraphs. Nothing for a version without subgraphs. The card asks
 * nothing again: the agent that asked does, with all.
 */
function ScopeTags({ record }: { record?: AskScopeRecord | null }) {
  const tags = scopeTags(record);
  if (!tags.length) return null;
  return (
    <ul className="ak-scope-tags" aria-label="Subgraphs read">
      {tags.map((t) => (
        <li key={`${t.kind}:${t.label}`}>
          <Tag icon={t.kind === "subgraph" ? undefined : Boxes}>{t.label}</Tag>
        </li>
      ))}
    </ul>
  );
}

/** What the question came to, or how far it is. */
function Body({ card, open }: { card: QuestionCard; open: Open }) {
  const { view } = card;
  switch (view.kind) {
    case "waiting":
    case "held":
    case "queued":
    case "running":
      return (
        <Note icon={LoaderCircle} title="Foundry is answering" live>
          Your agent will check back for the answer
          {card.askUrl ? ", or open it in the Analyst to watch." : "."}
        </Note>
      );
    case "retrying":
      return (
        <Note
          icon={LoaderCircle}
          title="An attempt failed. Helix will try again"
          live
        >
          {view.error}
        </Note>
      );
    case "cancelled":
      return (
        <Note icon={Ban} tone="muted" title="Cancelled">
          It stopped before it answered.
        </Note>
      );
    case "failed":
      return (
        <Note icon={CircleAlert} tone="danger" title="It couldn’t answer">
          {view.error}
        </Note>
      );
    case "budget_exhausted": {
      // The cap its result names, without its value: the card has no budget.
      const stop = budgetStop(view.result.limit);
      return (
        <Note icon={Gauge} tone="danger" title={stop.headline}>
          {stop.brief}
        </Note>
      );
    }
    case "cannot_answer": {
      const { result } = view,
        draft = draftLink(card),
        // Not found in the subgraphs it read: the rest may hold it, so it
        // says where it looked, never what the ontology lacks.
        notOpened = result.kind === "not_opened";
      const details = notOpened ? (
        <>
          {notFoundIn(result.scope)}{" "}
          {result.reason || "What it read doesn’t say."} Ask it again of every
          subgraph to search the rest.
        </>
      ) : (
        <>
          {result.kind && <Tag>{CANNOT_ANSWER_LABELS[result.kind]}</Tag>}{" "}
          {result.reason || "What it holds doesn’t say."}
          {result.gap && <> It lacks: {result.gap}</>}
        </>
      );
      const drafting = draft && (
        <div>
          <Button size="sm" onClick={() => open(draft)}>
            Draft a new version with this
          </Button>
        </div>
      );
      return card.compact ? (
        <div className="mx-stack">
          <Note
            icon={notOpened ? SearchX : FileQuestion}
            tone="muted"
            title={missingTitle(result)}
          />
          <details className="mx-more">
            <summary>Details</summary>
            <div className="mx-stack">
              <p className="mx-detail">{details}</p>
              {drafting}
            </div>
          </details>
        </div>
      ) : (
        <div className="mx-stack">
          <Note
            icon={notOpened ? SearchX : FileQuestion}
            tone="muted"
            title={
              notOpened
                ? CANNOT_ANSWER_LABELS.not_opened
                : "This ontology can’t answer that"
            }
          >
            {details}
          </Note>
          {drafting}
        </div>
      );
    }
    case "answered":
      return <Answered card={card} result={view.result} open={open} />;
  }
}

/**
 * What a card shows when drawing its answer throws (data the Analyst's
 * components didn't expect): that it couldn't, never a blank frame.
 */
class Drawn extends Component<
  { children: ReactNode; fallback: ReactNode },
  { failed: boolean }
> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  render() {
    return this.state.failed ? this.props.fallback : this.props.children;
  }
}

/**
 * The card: the question, then its answer or state, then the way to its
 * thread in the Analyst. Before the tool's result, `asking` is the question
 * from the tool's input.
 */
export function AnswerView({
  card,
  asking,
  open,
}: {
  card?: AnswerCard;
  asking?: string;
  open: Open;
}) {
  const question = card?.kind === "question" ? card.question : asking;
  return (
    <article className="mx-card" aria-label="Foundry answer">
      <header className="mx-head">
        <span className="mx-eyebrow">Foundry Analyst</span>
        {question && <h1 className="mx-question">{question}</h1>}
      </header>
      {!card ? (
        <Note icon={LoaderCircle} title="Asking Foundry" live />
      ) : card.kind === "refused" ? (
        <Note
          icon={CircleAlert}
          tone="danger"
          title="Foundry didn’t take the question"
        >
          {card.message}
        </Note>
      ) : (
        <>
          <Drawn
            key={card.finishedAt ?? card.view.kind}
            fallback={
              <Note
                icon={CircleAlert}
                tone="danger"
                title="This answer couldn’t be drawn here"
              >
                {card.askUrl ? "Open it in the Analyst to read it." : undefined}
              </Note>
            }
          >
            <Body card={card} open={open} />
            <ScopeTags
              record={
                "result" in card.view ? card.view.result?.scope : undefined
              }
            />
          </Drawn>
          {(card.askUrl || card.finishedAt) && (
            <footer className="mx-foot">
              {card.finishedAt && card.view.kind === "answered" && (
                <RelativeTime
                  className="mx-meta"
                  value={card.finishedAt}
                  prefix="Answered "
                />
              )}
              {card.askUrl && (
                <Button
                  size="sm"
                  variant="ghost"
                  iconRight={ExternalLink}
                  onClick={() => open(card.askUrl!)}
                >
                  Open in Analyst
                </Button>
              )}
            </footer>
          )}
        </>
      )}
    </article>
  );
}
