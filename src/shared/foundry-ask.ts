import type { AskLimit, CannotAnswerKind } from "./wfe";

/** A known gap kind; untrusted or absent values carry no classification. */
export function cannotAnswerKind(value: unknown): CannotAnswerKind | undefined {
  switch (value) {
    case "uncovered":
    case "after_as_of":
    case "undeclared_relation":
    case "undeclared_property":
    case "absent":
    case "not_opened":
      return value;
    default:
      return undefined;
  }
}

/** A cap the engine names; untrusted or absent values name none. */
export function askLimit(value: unknown): AskLimit | undefined {
  switch (value) {
    case "spend":
    case "steps":
    case "wall_time":
    case "context":
      return value;
    default:
      return undefined;
  }
}
