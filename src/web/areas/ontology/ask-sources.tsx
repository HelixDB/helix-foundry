import "./ask.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import {
  Copy,
  ExternalLink,
  GitFork,
  History,
  Shapes,
  ShieldAlert,
  Sigma,
  Table2,
  type LucideIcon,
} from "lucide-react";
import { Button, DropdownMenu, MenuItem, SourceLogo, cx } from "../../kit";
import { useWorkspace } from "../../ui";
import { chipLabel, type SourceCard, type SourceMark } from "./ask-model";

// An answer's sources as the Founder redesign shows them: a row of cards
// over the answer (number, app logo or the mark of what the load holds,
// app, title, "+N more"), one chip per run of side-by-side citations named
// by its first source ("Notion +1") whose menu previews each, and the
// answer's footer (Copy, how long it took). Built from what the answer
// and the app have read: a preview reads nothing more.

/** A citation of an answer, as its card and chip show it. */
export type CitedSource = {
  // Its number, by first use in the answer.
  n: number;
  card: SourceCard;
  // The citation in words (citationText): the card's and chip's names.
  label: string;
  // Its page in the app, when it has one.
  href?: string;
  // The step it came from, opened when it has no page.
  evidence?: string;
};

const ICONS: Record<Extract<SourceMark, { icon: string }>["icon"], LucideIcon> =
  {
    entity: Shapes,
    fact: GitFork,
    derived: Sigma,
    rule: ShieldAlert,
    history: History,
    result: Table2,
  };

/** A source's mark: its app's logo, or the icon of what the load holds. */
function Mark({ mark, size = 16 }: { mark: SourceMark; size?: number }) {
  if ("logo" in mark) return <SourceLogo source={mark.logo} size={size} />;
  const Icon = ICONS[mark.icon];
  return (
    <span className="ak-src-icon" style={{ width: size, height: size }}>
      <Icon size={Math.round(size * 0.75)} aria-hidden />
    </span>
  );
}

/**
 * The answer's sources as cards, numbered as its chips; past `shown`, a
 * "+N more" card shows the rest. A card opens its source's page, or the
 * step it came from.
 */
export function SourceCards({
  sources,
  shown = 3,
  onShowStep,
}: {
  sources: readonly CitedSource[];
  shown?: number;
  onShowStep: (evidence: string) => void;
}) {
  const [all, setAll] = useState(false);
  const cut = all || sources.length <= shown + 1 ? sources.length : shown;
  return (
    <ol className="ak-cards" aria-label="Sources">
      {sources.slice(0, cut).map((s) => {
        const body = (
          <>
            <span className="ak-card-head">
              <Mark mark={s.card.mark} />
              <span className="ak-card-app">{s.card.app}</span>
              <span className="ak-card-n" aria-hidden>
                {s.n}
              </span>
            </span>
            <span className="ak-card-title">{s.card.title}</span>
          </>
        );
        const name = `Source ${s.n}: ${s.label}`;
        return (
          <li key={s.n} className="ak-card-item">
            {s.href ? (
              <Link
                className="ak-card"
                to={s.href}
                aria-label={name}
                title={s.label}
              >
                {body}
              </Link>
            ) : s.evidence ? (
              <button
                type="button"
                className="ak-card"
                aria-label={name}
                title={s.label}
                onClick={() => onShowStep(s.evidence!)}
              >
                {body}
              </button>
            ) : (
              <span className="ak-card" aria-label={name} title={s.label}>
                {body}
              </span>
            )}
          </li>
        );
      })}
      {cut < sources.length && (
        <li className="ak-card-item">
          <button
            type="button"
            className="ak-card ak-card-more"
            aria-label={`Show ${sources.length - cut} more sources`}
            onClick={() => setAll(true)}
          >
            <span className="ak-card-more-n">+{sources.length - cut}</span>
            <span className="ak-card-app">more</span>
          </button>
        </li>
      )}
    </ol>
  );
}

/**
 * A run of side-by-side citations as one chip, named by its first source
 * ("Notion +1"); it opens a menu previewing each: its mark, app and title,
 * opening its page (or the step it came from), and its page at the source.
 */
export function CiteChip({
  sources,
  onShowStep,
}: {
  sources: readonly CitedSource[];
  onShowStep: (evidence: string) => void;
}) {
  const cards = sources.map((s) => s.card);
  return (
    <DropdownMenu
      label={`Cited ${sources.map((s) => s.n).join(", ")}: ${sources.map((s) => s.label).join("; ")}`}
      className="ak-cite"
      triggerClassName="ak-chip"
      trigger={chipLabel(cards)}
    >
      {sources.map((s) => {
        const item = (
          <span className="ak-cite-item">
            <Mark mark={s.card.mark} />
            <span className="ak-cite-text">
              <span className="ak-cite-app">{s.card.app}</span>
              <span className="ak-cite-title">{s.card.title}</span>
            </span>
            <span className="ak-card-n" aria-hidden>
              {s.n}
            </span>
          </span>
        );
        return (
          <div key={s.n} className="ak-cite-source" role="none">
            {s.href ? (
              <MenuItem to={s.href}>{item}</MenuItem>
            ) : (
              <MenuItem
                disabled={!s.evidence}
                onSelect={() => s.evidence && onShowStep(s.evidence)}
              >
                {item}
              </MenuItem>
            )}
            {s.card.url && (
              <MenuItem icon={ExternalLink} href={s.card.url} external>
                Open in {s.card.app}
              </MenuItem>
            )}
          </div>
        );
      })}
    </DropdownMenu>
  );
}

/**
 * Under an answer: Copy (its words, without chips) and how long it took
 * ("Answered in 3.4s"), each when known. `label` names Copy where a Founder
 * turn shows two: the Analyst's answer and Founder's reply.
 */
export function AnswerFoot({
  text,
  took,
  label = "Copy the answer",
  className,
}: {
  text: string;
  took?: string;
  label?: string;
  className?: string;
}) {
  const { notify } = useWorkspace();
  return (
    <div className={cx("ak-answer-foot", className)}>
      {text && (
        <Button
          size="sm"
          variant="ghost"
          icon={Copy}
          aria-label={label}
          title="Copy"
          onClick={() =>
            void navigator.clipboard
              .writeText(text)
              .then(() => notify("Copied the answer."))
              .catch(() => notify("Couldn’t copy the answer.", true))
          }
        />
      )}
      {took && <span className="ak-answer-took">Answered in {took}</span>}
    </div>
  );
}
