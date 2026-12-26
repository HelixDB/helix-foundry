// The Agents editor's undo and redo, as pure functions over a history:
// what the draft was before each change (`past`, newest last) and what was
// undone (`future`, next first). Each entry keeps its draft (null: as
// saved), the automation it builds on (`base`, whose revision a save names)
// and `where` the change after it was made, so undoing one made on another
// tab can say so; or, for steps moved on the canvas (which save on their
// own, apart from the draft), where those steps were. No React, no calls.

/** A draft kept to go back or forward to, and where the change it led to was made. */
export type Kept<D, B> = { draft: D | null; base?: B; where: Where };
/** Steps moved on the canvas: each one's place before the move. */
export type Moved<P> = { places: P; where: Where };
export type Where = "steps" | "settings";
/** An entry as given to undo or redo: its `where` is the change undone's. */
export type Now<K> = K extends unknown ? Omit<K, "where"> : never;
export type History<K> = { past: K[]; future: K[] };

/** Changes kept to undo. */
export const HISTORY = 100;

// An entry as given, with the `where` of the change undone: a K, which
// TypeScript can't see through the distributed Omit.
const withWhere = <K>(now: Now<K>, where: Where) =>
  ({ ...now, where }) as unknown as K;

export const emptyHistory = <K>(): History<K> => ({ past: [], future: [] });

/**
 * The history after a change from `before`: kept to undo, the newest of
 * HISTORY, and nothing left to redo. A change that goes on from the last
 * (`merge`: typing on in one field) keeps the entry already there.
 *
 * @example
 * record({ past: [a], future: [b] }, c, false).past; // [a, c]
 */
export function record<K>(
  h: History<K>,
  before: K,
  merge: boolean,
): History<K> {
  return {
    past: merge && h.past.length ? h.past : [...h.past, before].slice(-HISTORY),
    future: [],
  };
}

/**
 * Undo: the entry to go back to and the history after it, `now` kept to
 * redo with where the change undone was made; undefined with nothing to undo.
 *
 * @example
 * undo({ past: [a], future: [] }, now)?.to; // a
 */
export function undo<K extends { where: Where }>(
  h: History<K>,
  now: Now<K>,
): { to: K; history: History<K> } | undefined {
  const to = h.past[h.past.length - 1];
  if (!to) return undefined;
  return {
    to,
    history: {
      past: h.past.slice(0, -1),
      future: [withWhere(now, to.where), ...h.future],
    },
  };
}

/**
 * Redo: the entry to go forward to and the history after it, `now` kept to
 * undo again; undefined with nothing to redo.
 *
 * @example
 * redo({ past: [], future: [b] }, now)?.to; // b
 */
export function redo<K extends { where: Where }>(
  h: History<K>,
  now: Now<K>,
): { to: K; history: History<K> } | undefined {
  const to = h.future[0];
  if (!to) return undefined;
  return {
    to,
    history: {
      past: [...h.past, withWhere(now, to.where)],
      future: h.future.slice(1),
    },
  };
}

/** The history with every entry changed alike (a rename or a move, saved at once). */
export const eachKept = <K>(h: History<K>, f: (k: K) => K): History<K> => ({
  past: h.past.map(f),
  future: h.future.map(f),
});
