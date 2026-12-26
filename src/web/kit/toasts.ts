// The toast stack's rules, apart from ./Toaster.tsx so they test without a
// DOM: how long a toast stays, and how a new one joins the stack.

export type ToastTone = "info" | "success" | "error";

/** A button on a toast. `shortcut` names a key that does the same. */
export type ToastAction = {
  label: string;
  onClick: () => void;
  shortcut?: string;
};

/**
 * An undoable action's two ends: `undo` puts it back, `commit` makes it
 * stick. Exactly one of them runs, once (`settle` in ./Toaster.tsx).
 */
export type ToastUndo = {
  // Each says whether it ran: false once the other end (or itself) has.
  undo: () => boolean;
  commit: () => boolean;
  done: string;
};

export type ToastItem = {
  // The element's key. A repeat or an update takes a new one, so its clock
  // starts again and its count pulses.
  key: number;
  // What makes two toasts the same: an explicit id, else tone and text.
  id: string;
  text: string;
  tone: ToastTone;
  action?: ToastAction;
  undo?: ToastUndo;
  // How many times the same toast was asked for while it showed.
  count: number;
  // ms its clock runs for, while it is the front toast and can be read.
  duration: number;
  // Takes the place of one that showed (same id): no entrance, so it
  // changes where it stands; a pulse of its count when it says the same.
  repeat: boolean;
  leaving: boolean;
};

/** At most this many show; the rest wait, hidden, for one to leave. */
export const MAX_SHOWN = 3;

/**
 * How long a toast stays: long enough to read. 1.8 s and 55 ms a character,
 * between 4 and 10 s; errors half as long again (up to 15 s); a toast with a
 * button at least 6 s, so it can be reached.
 */
export function readTime(
  text: string,
  tone: ToastTone = "info",
  action = false,
): number {
  const read = Math.min(10_000, Math.max(4_000, 1_800 + 55 * [...text].length));
  const toned = tone === "error" ? Math.min(15_000, read * 1.5) : read;
  return action ? Math.max(6_000, toned) : toned;
}

/**
 * Adds a toast to the stack, newest last. One like a toast already showing
 * (same id) replaces it at the front instead: counted when it says the same
 * thing, else updated in place. Undoable toasts never merge: each holds its
 * own action.
 */
export function pushToast(
  list: readonly ToastItem[],
  next: Omit<ToastItem, "count" | "repeat" | "leaving">,
): ToastItem[] {
  const same = next.undo
    ? undefined
    : list.find((t) => t.id === next.id && !t.leaving && !t.undo);
  const again = !!same && same.text === next.text && same.tone === next.tone;
  return [
    ...list.filter((t) => t !== same),
    {
      ...next,
      count: again ? same.count + 1 : 1,
      repeat: !!same,
      leaving: false,
    },
  ];
}

/** The toasts that show, front first: the newest MAX_SHOWN not leaving. */
export function shownToasts(list: readonly ToastItem[]): ToastItem[] {
  return list
    .filter((t) => !t.leaving)
    .reverse()
    .slice(0, MAX_SHOWN);
}
