-- +goose Up
-- How the people who asked grade Ask's answers: one rating per person per
-- answered or cannot_answer question, 1 (poor) to 5 (excellent), with an
-- optional note. Rating again replaces the row (RateFoundryQuestion), so
-- updated_at is when it was last rated. The ratings are labelled answers to
-- evaluate Ask against, read with their questions by question_id.
--
-- A new table only: nothing here changes or reads another, and an older
-- binary never names it. The Down is for a local database.
CREATE TABLE foundry_question_ratings (
  question_id CHAR(26)    NOT NULL,
  user_id     VARCHAR(64) NOT NULL,
  rating      TINYINT     NOT NULL,
  note        TEXT        NULL,
  created_at  DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at  DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (question_id, user_id),
  CONSTRAINT foundry_question_ratings_rating_chk CHECK (rating BETWEEN 1 AND 5)
);

-- +goose Down
DROP TABLE foundry_question_ratings;
