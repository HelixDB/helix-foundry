import { useSyncExternalStore } from "react";
import { writeStorage } from "../kit/util";
import { isMac } from "../kit/keys";

// Whether single-key shortcuts work (Settings › Appearance, and the
// shortcut sheets of the review walk and the Explorer), kept per browser
// (WCAG 2.1.4): speech input "types" letters, and a brushed key shouldn't
// decide a review card. Off, every shortcut that is one letter, digit or
// symbol does nothing (the walk's digits, N, X and G; the Explorer's / ? [ ]
// R E H P; an agent's A and ]); keys with ⌘ or Ctrl, the arrows, Enter on
// controls and Escape keep working. Every reader shows the same setting,
// also one changed in another tab (a storage event).

/** Where the setting is kept: only "off" turns single keys off. */
export const SINGLE_KEYS_KEY = "foundry.shortcuts.single";

/**
 * A stored value as the setting: on unless the browser stored off.
 *
 * @example parseSingleKeys("off") // false
 */
export const parseSingleKeys = (raw: string | null | undefined): boolean =>
  raw !== "off";

const listeners = new Set<() => void>();
function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  const other = (e: StorageEvent) => {
    if (e.key === SINGLE_KEYS_KEY || e.key === null) listener();
  };
  window.addEventListener("storage", other);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", other);
  };
}
// This tab's own choice, which holds for the visit when storage is blocked.
let chosen: boolean | undefined;
/**
 * Whether single keys work: stored, else this tab's choice, else on. Key
 * handlers read it as each key is pressed.
 */
export const singleKeysOn = () => {
  try {
    return parseSingleKeys(localStorage.getItem(SINGLE_KEYS_KEY));
  } catch {
    return chosen ?? true;
  }
};

/** Stores whether single keys work, and tells every reader in this tab. */
export function setSingleKeys(next: boolean) {
  chosen = next;
  // On is the default, so it clears the key.
  writeStorage(SINGLE_KEYS_KEY, next ? null : "off");
  listeners.forEach((listener) => listener());
}

/** Whether single keys work, and a setter that stores it. On by default. */
export function useSingleKeys() {
  const on = useSyncExternalStore(subscribe, singleKeysOn, () => true);
  return [on, setSingleKeys] as const;
}

/**
 * The switch, as Settings › Appearance and the shortcut sheets show it, with
 * what it does in a line under it.
 */
export function SingleKeysSwitch() {
  const [on, setOn] = useSingleKeys();
  return (
    <div className="hf-single-keys">
      <label className="checkbox">
        <input
          type="checkbox"
          role="switch"
          checked={on}
          onChange={(e) => setOn(e.target.checked)}
        />
        Single-key shortcuts
      </label>
      <p className="hf-single-keys-note">
        Off, a shortcut of one letter, digit or symbol does nothing, so speech
        input or a brushed key can’t act. {isMac() ? "⌘" : "Ctrl"} shortcuts,
        the arrows, Enter and Esc still work.
      </p>
    </div>
  );
}
