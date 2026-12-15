import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ANSWER_LENGTHS,
  MAX_INSTRUCTION,
  answerLength,
  canonicalLanguage,
  languageName,
  styleRefusal,
  trimInstruction,
  type AnswerLength,
} from "../../../shared/answer-style";
import type {
  FoundryAnswerSettings,
  FoundryAnswerSettingsResponse,
  UpdateAnswerSettingsRequest,
} from "../../../shared/wfe";
import { SELF_HOSTED } from "../../../shared/deployment";
import { api } from "../../api";
import {
  Button,
  KeyValue,
  Panel,
  Segmented,
  Select,
  SkeletonText,
  formatDate,
} from "../../kit";
import { formatNumber } from "../../kit/util";
import { useWorkspace } from "../../ui";

// Settings › Threads' Answers: how the workspace's answers read, in every build. The
// ontology agent writes every answer (the Analyst's, Founder's and agents'
// through the Helix MCP) in its language, length and style note; agents'
// answer cards draw compactly when owners or admins turn that on, and agents
// are told the style when they next connect. Owners and admins change it;
// everyone else reads it.

const path = (ws: string) =>
  `/v1/workspaces/${encodeURIComponent(ws)}/foundry/answer-settings`;
const settingsQuery = (ws: string) => ({
  queryKey: [ws, "foundry-answer-settings"],
  queryFn: async () =>
    (await api<FoundryAnswerSettingsResponse>(path(ws))).settings || {},
});

// The languages listed by name; any other is typed as its tag.
const LANGUAGES = [
  "ar",
  "zh-Hans",
  "zh-Hant",
  "nl",
  "en",
  "fr",
  "de",
  "hi",
  "id",
  "it",
  "ja",
  "ko",
  "pl",
  "pt",
  "pt-BR",
  "es",
  "sv",
  "tr",
  "uk",
  "vi",
];
const SAME = "",
  OTHER = "other";

const LENGTH_LABEL: Record<AnswerLength, string> = {
  FOUNDRY_ANSWER_LENGTH_SHORT: "Short",
  FOUNDRY_ANSWER_LENGTH_STANDARD: "Standard",
  FOUNDRY_ANSWER_LENGTH_DETAILED: "Detailed",
};
const LENGTH_HINT: Record<AnswerLength, string> = {
  FOUNDRY_ANSWER_LENGTH_SHORT:
    "About 60 words: the result first or, when data is missing, the gap in one sentence.",
  FOUNDRY_ANSWER_LENGTH_STANDARD: "As long as the answer needs.",
  FOUNDRY_ANSWER_LENGTH_DETAILED:
    "The figures behind the result, what each part rests on, and what the reads didn’t cover.",
};

const languageLabel = (tag: string) =>
  tag ? `${languageName(tag)} (${tag})` : "Same as the question";

export function AnswersTab() {
  const { id } = useWorkspace();
  const query = useQuery(settingsQuery(id));
  const title = "How answers read",
    subtitle = `How Foundry writes answers here: the Analyst’s, Founder’s and agents’ through ${SELF_HOSTED ? "the MCP" : "the Helix MCP"}. It changes how an answer reads, never what it says or cites.`;
  const s = query.data;
  if (query.isPending)
    return (
      <Panel title={title} subtitle={subtitle}>
        <SkeletonText lines={4} />
      </Panel>
    );
  if (!s)
    return (
      <Panel title={title} subtitle={subtitle}>
        <p role="alert" className="hf-form-error">
          Couldn’t read the setting. {query.error?.message}
        </p>
        <Button size="sm" onClick={() => void query.refetch()}>
          Retry
        </Button>
      </Panel>
    );
  return (
    <Panel title={title} subtitle={subtitle}>
      {s.canChange ? (
        // A save starts the form again from what was stored.
        <AnswersForm key={s.updatedAt ?? ""} settings={s} />
      ) : (
        <>
          <KeyValue
            items={[
              { label: "Language", value: languageLabel(s.language || "") },
              { label: "Length", value: LENGTH_LABEL[answerLength(s.length)] },
              { label: "Style note", value: s.instruction || "None" },
              {
                label: "Agents’ answer cards",
                value: s.compactWidgets ? "Compact" : "In full",
              },
            ]}
          />
          <p className="wk-note">Only owners and admins change these.</p>
        </>
      )}
      {s.updatedAt && (
        <p className="wk-note">
          Last changed on {formatDate(s.updatedAt, false)}.
        </p>
      )}
    </Panel>
  );
}

function AnswersForm({ settings: s }: { settings: FoundryAnswerSettings }) {
  const { id, notify } = useWorkspace(),
    qc = useQueryClient();
  const stored = s.language || "";
  const listed = !stored || LANGUAGES.includes(stored);
  const [choice, setChoice] = useState(listed ? stored : OTHER),
    [typed, setTyped] = useState(listed ? "" : stored),
    [length, setLength] = useState(answerLength(s.length)),
    [instruction, setInstruction] = useState(s.instruction || ""),
    [compact, setCompact] = useState(!!s.compactWidgets),
    [pending, setPending] = useState(false),
    [error, setError] = useState("");
  const language = choice === OTHER ? typed : choice;
  const chars = [...trimInstruction(instruction)].length,
    tagValid = choice !== OTHER || !!canonicalLanguage(typed),
    refusal = styleRefusal(language, instruction),
    noteRefusal = styleRefusal("", instruction);
  const changed =
    (canonicalLanguage(language) ?? language) !== stored ||
    length !== answerLength(s.length) ||
    trimInstruction(instruction) !== (s.instruction || "") ||
    compact !== !!s.compactWidgets;
  const options = [
    { value: SAME, label: "Same as the question" },
    ...LANGUAGES.map((tag) => ({ value: tag, label: languageName(tag) })).sort(
      (a, b) => a.label.localeCompare(b.label, "en"),
    ),
    { value: OTHER, label: "Another language…" },
  ];
  const save = async () => {
    setPending(true);
    setError("");
    try {
      const body: UpdateAnswerSettingsRequest = {
        language,
        length,
        instruction,
        compactWidgets: compact,
      };
      qc.setQueryData(
        settingsQuery(id).queryKey,
        (await api<FoundryAnswerSettingsResponse>(path(id), body, "PATCH"))
          .settings || {},
      );
      notify("Answer settings saved");
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setPending(false);
    }
  };
  return (
    <>
      <div className="hf-field">
        <span>Language</span>
        <Select
          label="Language"
          value={choice}
          options={options}
          disabled={pending}
          onChange={setChoice}
        />
        <small>
          Answers are written in this language, whatever the question’s.
        </small>
      </div>
      {choice === OTHER && (
        <label className="hf-field">
          <span>Language tag</span>
          <input
            value={typed}
            placeholder="e.g. fr-CA"
            disabled={pending}
            aria-invalid={!!typed.trim() && !tagValid}
            aria-describedby="wk-answer-tag-hint"
            onChange={(e) => setTyped(e.target.value)}
          />
          <small id="wk-answer-tag-hint">
            {typed.trim() && !tagValid
              ? "That isn’t a known language’s tag, such as fr or pt-BR."
              : typed.trim()
                ? languageLabel(canonicalLanguage(typed)!)
                : "A BCP 47 tag, such as fr or pt-BR."}
          </small>
        </label>
      )}
      <div className="hf-field">
        <span>Length</span>
        {/* The kit's Segmented takes no disabled: its fieldset turns its
            buttons off while a save is under way, as the other fields. */}
        <fieldset className="plain-fieldset" disabled={pending}>
          <Segmented
            label="Length"
            value={length}
            options={ANSWER_LENGTHS.map((l) => ({
              value: l,
              label: LENGTH_LABEL[l],
            }))}
            onChange={(v) => setLength(answerLength(v))}
          />
        </fieldset>
        <small>{LENGTH_HINT[length]}</small>
      </div>
      <label className="hf-field">
        <span>Style note</span>
        <textarea
          rows={3}
          value={instruction}
          placeholder="e.g. Use our product names, and amounts in euros."
          disabled={pending}
          aria-invalid={!!noteRefusal}
          aria-describedby="wk-answer-note-hint"
          onChange={(e) => setInstruction(e.target.value)}
        />
        <small id="wk-answer-note-hint">
          {chars > MAX_INSTRUCTION
            ? `${formatNumber(chars - MAX_INSTRUCTION)} characters too long.`
            : noteRefusal
              ? "Keep the note to one line, without control characters."
              : `Optional, in your own words. ${formatNumber(MAX_INSTRUCTION - chars)} characters left.`}
        </small>
      </label>
      <label className="checkbox">
        <input
          type="checkbox"
          role="switch"
          checked={compact}
          disabled={pending}
          onChange={(e) => setCompact(e.target.checked)}
        />
        Compact answer cards for agents
      </label>
      <p className="wk-note">
        An agent’s answer card shows the result, or what data is missing, first
        and folds the rest away. The Analyst always shows answers in full.
      </p>
      {error && (
        <p role="alert" className="hf-form-error">
          {error}
        </p>
      )}
      <div className="hf-form-actions">
        <Button
          variant="primary"
          pending={pending}
          disabled={!changed || !!refusal || !tagValid}
          onClick={() => void save()}
        >
          Save
        </Button>
      </div>
      <p className="wk-note">
        Questions follow it from their next attempt. Agents pick it up when they
        next connect.
      </p>
    </>
  );
}
