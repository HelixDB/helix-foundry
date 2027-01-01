import { createContext, useContext } from "react";

/**
 * A Founder turn's work line (dock.tsx TurnView), as the Analyst questions
 * the turn shows inline see it (ask.tsx QuestionCard): each question's
 * steps show on the turn's rail in place of the step that asked it, so the
 * turn has one work line. A question says how many steps it has (`count`,
 * undefined until its steps are read, and once it is gone), renders them
 * into its place on the rail (`slot`, by question id, null until the rail
 * has made room for them) while the rail shows (`open`: the turn is live,
 * or its Worked disclosure is open), and opens the rail to light one of
 * them (`reveal`). `closed` is a chat that read its person's Gmail, where
 * nothing offers to take an answer out of it (Add to dashboard). No context: the question shows its own trace.
 */
export type TurnTrace = {
  open: boolean;
  closed: boolean;
  slot: (questionId: string) => HTMLElement | null;
  reveal: () => void;
  count: (questionId: string, steps: number | undefined) => void;
};

export const TurnTraceContext = createContext<TurnTrace | null>(null);

/** The work line of the Founder turn this is shown in, if any. */
export const useTurnTrace = () => useContext(TurnTraceContext);
