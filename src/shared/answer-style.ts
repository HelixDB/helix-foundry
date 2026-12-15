import type { FoundryAnswerLength } from "./wfe";

// A workspace's answer style (wfe.ts "Answers"), checked as the backend
// checks it (backend/store/model: NewAnswerStyle), in its words: by
// Settings › Threads' Answers before it saves, and by the mock as the backend refuses.

/** The longest language tag a style holds, in characters. */
export const MAX_LANGUAGE = 35;
/** The longest style note, in characters (Unicode code points). */
export const MAX_INSTRUCTION = 300;

/** How long answers run, by the API's name. */
export const ANSWER_LENGTHS = [
  "FOUNDRY_ANSWER_LENGTH_SHORT",
  "FOUNDRY_ANSWER_LENGTH_STANDARD",
  "FOUNDRY_ANSWER_LENGTH_DETAILED",
] as const satisfies readonly FoundryAnswerLength[];
export type AnswerLength = (typeof ANSWER_LENGTHS)[number];

/**
 * A length as the API answers it: UNSPECIFIED, missing or unknown is
 * standard.
 *
 * @example
 * answerLength("FOUNDRY_ANSWER_LENGTH_SHORT"); // "FOUNDRY_ANSWER_LENGTH_SHORT"
 * answerLength(undefined); // "FOUNDRY_ANSWER_LENGTH_STANDARD"
 */
export const answerLength = (l?: string): AnswerLength =>
  ANSWER_LENGTHS.find((x) => x === l) ?? "FOUNDRY_ANSWER_LENGTH_STANDARD";

const TAG_FORM = /^[A-Za-z]{2,8}(-[A-Za-z0-9]{1,8})*$/;
// Go's unicode.IsSpace and a byte order mark: what the backend trims.
const EDGE_SPACE = /^[\s\u0085\ufeff]+|[\s\u0085\ufeff]+$/g;
// Control characters (C0, DEL, C1) and the line and paragraph separators.
// eslint-disable-next-line no-control-regex
const CONTROL = /[\u0000-\u001f\u007f-\u009f\u2028\u2029]/;

const languageNames = new Intl.DisplayNames(["en"], {
  type: "language",
  fallback: "none",
});

/**
 * A BCP 47 tag in its canonical form, or undefined unless it is one that
 * names a known language and fits the engine's LanguageTag. Blank is "", the
 * question's own language.
 *
 * @example
 * canonicalLanguage(" pt-br "); // "pt-BR"
 * canonicalLanguage(""); // ""
 * canonicalLanguage("french"); // undefined
 */
export function canonicalLanguage(tag: string): string | undefined {
  const t = tag.trim();
  if (!t) return "";
  if (t.length > MAX_LANGUAGE || !TAG_FORM.test(t)) return undefined;
  try {
    const [canonical] = Intl.getCanonicalLocales(t);
    const base = new Intl.Locale(canonical!).language;
    return base !== "und" &&
      canonical!.length <= MAX_LANGUAGE &&
      TAG_FORM.test(canonical!) &&
      languageNames.of(base)
      ? canonical
      : undefined;
  } catch {
    return undefined;
  }
}

/**
 * A style note trimmed as the backend stores it.
 *
 * @example
 * trimInstruction("  Lead with the figure.\n"); // "Lead with the figure."
 */
export const trimInstruction = (s: string) => s.replace(EDGE_SPACE, "");

/**
 * Why the backend would refuse a style, in its words, or undefined when it
 * takes it.
 *
 * @example
 * styleRefusal("fr", "Be brief."); // undefined
 * styleRefusal("xx", ""); // 'invalid answer style: language "xx" is not a BCP 47 tag of a known language, such as fr or pt-BR'
 * styleRefusal("", "One.\nTwo."); // "invalid answer style: the instruction is one line, without control characters"
 */
export function styleRefusal(
  language: string,
  instruction: string,
): string | undefined {
  if (canonicalLanguage(language) === undefined)
    return `invalid answer style: language "${language.trim()}" is not a BCP 47 tag of a known language, such as fr or pt-BR`;
  const note = trimInstruction(instruction),
    n = [...note].length;
  if (n > MAX_INSTRUCTION)
    return `invalid answer style: the instruction is ${n} characters, at most ${MAX_INSTRUCTION}`;
  if (CONTROL.test(note))
    return "invalid answer style: the instruction is one line, without control characters";
  return undefined;
}

/**
 * A language's name in English, for a tag the page lists: "French (Canada)"
 * for fr-CA; the tag itself when it has none.
 *
 * @example
 * languageName("pt-BR"); // "Brazilian Portuguese"
 */
export function languageName(tag: string): string {
  try {
    return languageNames.of(tag) ?? tag;
  } catch {
    return tag;
  }
}
