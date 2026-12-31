import type { PreparedSetup } from "../../../shared/prepared-setup";
import type { FoundryCompanyResearch } from "../../../shared/wfe";
import { MAX_GOAL_DATA } from "./goal-prompt";
import { correctedSummary, type CompanyChoice } from "./model";
import type { Saved } from "./new-ontology";

// The new-ontology wizard's choices from a setup Helix prepared for a
// company (src/shared/prepared-setup.ts), pure. The setup stands as the
// company's research under an id of its own, which no workspace holds: what
// asks the WFE by it (draft-goal) makes real research first
// (./new-ontology.tsx writeGoal).

const PREPARED = "prepared:";

/** Whether research came from a prepared setup, not from this workspace. */
export const isPrepared = (research: Pick<FoundryCompanyResearch, "id">) =>
  research.id.startsWith(PREPARED);

/** The research with its own answers: its summary, and each question's best guess. */
export const asResearched = (
  research: FoundryCompanyResearch,
): CompanyChoice => ({
  research,
  summary: research.summary || "",
  answers: new Map(
    (research.questions || []).map((q) => [q.id, q.bestGuess || ""]),
  ),
});

/** What a goal drafted from `company` is written from, to tell whether it changed since. */
export const answersKey = (company: CompanyChoice | null): string =>
  JSON.stringify([
    company && correctedSummary(company),
    ...(company?.answers || []),
  ]);

/** The wizard's choices as the setup at `token` fills them in, under a new client token. */
export function savedFrom(
  token: string,
  setup: PreparedSetup,
  clientToken: string,
): Saved {
  const { research, summary, answers } = asResearched({
    id: PREPARED + token,
    domain: setup.domain,
    companyName: setup.companyName,
    summary: setup.summary,
    suggestedName: setup.name,
    questions: setup.questions.map((q, i) => ({ id: `q${i + 1}`, ...q })),
    fetched: true,
  });
  return {
    domain: setup.domain,
    company: { research, summary, answers: [...answers] },
    drafted: { goal: setup.goal, name: setup.name },
    writtenFrom: answersKey({ research, summary, answers }),
    name: "",
    database: null,
    connectorIds: null,
    eventSources: [],
    setIds: [],
    goal: setup.goal,
    token: clientToken,
    made: {},
    planMode: "draft",
    startWith: setup.sources,
  };
}

/**
 * draft-goal's `data` for a prepared setup: what was answered, since its
 * questions aren't the research's own, then the chosen data, within
 * MAX_GOAL_DATA characters.
 */
export function preparedGoalData(company: CompanyChoice, data: string): string {
  const answered = (company.research.questions || []).flatMap((q) => {
    const answer = company.answers.get(q.id)?.trim();
    return answer ? [`- ${q.question}\n  ${answer}`] : [];
  });
  const text = [
    ...(answered.length
      ? [`What the company answered:\n${answered.join("\n")}`]
      : []),
    ...(data ? [data] : []),
  ].join("\n\n");
  return [...text].slice(0, MAX_GOAL_DATA).join("");
}
