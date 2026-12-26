import { useState, type FormEvent } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Star } from "lucide-react";
import type { FoundryQuestion, QuestionRating } from "../../../shared/wfe";
import { Button, IconButton, cx } from "../../kit";
import { useWorkspace } from "../../ui";
import { useAreaLevels } from "../workspace/roles-access";
import { rateQuestion } from "./queries";
import { errorText } from "../../api";

/** What each grade means, for its button's label. */
const GRADES = ["Poor", "Weak", "Okay", "Good", "Excellent"] as const;
/** The longest note the WFE takes, in characters. */
const MAX_NOTE = 2000;

/**
 * Under an answer: the signed-in person's grade of it, 1 to 5, and an
 * optional note. A grade saves at once (with the note saved before); the
 * note opens below once there is a grade. Anyone who sees the answer rates
 * it, members too; each person has one rating per answer, replaced by the
 * next. Rating needs the Analyst or Founder at Edit (Settings › Roles), as
 * the API's RateFoundryQuestion does.
 */
export function AnswerRating({
  ontologyId,
  q,
}: {
  ontologyId: string;
  q: FoundryQuestion;
}) {
  const { id: ws } = useWorkspace(),
    levels = useAreaLevels();
  const qc = useQueryClient();
  // What the last save returned, until the list read again has it.
  const [saved, setSaved] = useState<QuestionRating | null>(null);
  const mine = saved ?? (q.myRating?.rating ? q.myRating : null);
  const [hover, setHover] = useState(0),
    [noting, setNoting] = useState(false),
    [note, setNote] = useState(""),
    [pending, setPending] = useState(false),
    [error, setError] = useState("");
  const save = async (rating: number, text: string) => {
    setPending(true);
    setError("");
    try {
      const r = await rateQuestion(ws, ontologyId, q.id, {
        rating,
        note: text.trim(),
      });
      setSaved(r.question.myRating ?? { rating, note: text.trim() });
      setNoting(false);
      void qc.invalidateQueries({
        queryKey: [ws, "ontology", ontologyId, "questions"],
      });
    } catch (e) {
      setError(errorText(e));
    } finally {
      setPending(false);
    }
  };
  if (levels("analyst") !== "edit" && levels("founder") !== "edit") return null;
  const lit = hover || mine?.rating || 0;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (mine?.rating) void save(mine.rating, note);
  };
  return (
    <div className="ak-rate">
      <div className="ak-rate-row">
        <span className="ak-rate-label">
          {mine?.rating
            ? `You rated it ${GRADES[mine.rating - 1].toLowerCase()}`
            : "Rate this answer"}
        </span>
        <div
          role="group"
          aria-label="Rate this answer"
          className="ak-rate-stars"
          onMouseLeave={() => setHover(0)}
        >
          {GRADES.map((grade, i) => (
            <IconButton
              key={grade}
              size="sm"
              icon={Star}
              label={`${i + 1} of 5: ${grade}`}
              aria-pressed={mine?.rating === i + 1}
              className={cx("ak-rate-star", i < lit && "is-on")}
              disabled={pending}
              onMouseEnter={() => setHover(i + 1)}
              onFocus={() => setHover(i + 1)}
              onBlur={() => setHover(0)}
              onClick={() => void save(i + 1, mine?.note ?? "")}
            />
          ))}
        </div>
        {mine?.rating && !noting && (
          <Button
            size="sm"
            variant="ghost"
            onClick={() => {
              setNote(mine.note ?? "");
              setNoting(true);
            }}
          >
            {mine.note ? "Edit note" : "Add a note"}
          </Button>
        )}
      </div>
      {mine?.note && !noting && <p className="ak-rate-note">{mine.note}</p>}
      {noting && (
        <form className="ak-rate-form" onSubmit={submit}>
          <label className="hf-field">
            <span>What was right or wrong with it?</span>
            <textarea
              rows={3}
              maxLength={MAX_NOTE}
              value={note}
              onChange={(e) => setNote(e.target.value)}
              autoFocus
            />
          </label>
          <div className="ak-rate-actions">
            <Button size="sm" variant="primary" type="submit" pending={pending}>
              Save note
            </Button>
            <Button size="sm" variant="ghost" onClick={() => setNoting(false)}>
              Cancel
            </Button>
          </div>
        </form>
      )}
      {error && (
        <p className="hf-form-error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
