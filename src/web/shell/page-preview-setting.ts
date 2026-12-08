import { useSyncExternalStore } from "react";
import { writeStorage } from "../kit/util";
import { PREVIEWS_KEY, parsePreviews } from "./page-preview-model";

// Whether the sidebar shows page previews (Settings › Appearance), kept per
// browser. Every reader shows the same setting, also one changed in another
// tab (a storage event).

const listeners = new Set<() => void>();
const notify = () => listeners.forEach((listener) => listener());

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  const other = (e: StorageEvent) => {
    if (e.key === PREVIEWS_KEY || e.key === null) listener();
  };
  window.addEventListener("storage", other);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", other);
  };
}
// This tab's own choice, which holds for the visit when storage is blocked
// (the write fails, and reading it back would undo the choice).
let chosen: boolean | undefined;
/** Whether previews are on: stored, else this tab's choice, else on. */
export const previewsOn = () => {
  try {
    return parsePreviews(localStorage.getItem(PREVIEWS_KEY));
  } catch {
    return chosen ?? true;
  }
};

/** Stores whether previews are on, and tells every reader in this tab. */
export function setPreviews(next: boolean) {
  chosen = next;
  // On is the default, so it clears the key.
  writeStorage(PREVIEWS_KEY, next ? null : "off");
  notify();
}

/** Whether previews are on, and a setter that stores it. On by default. */
export function usePreviewsSetting() {
  const on = useSyncExternalStore(subscribe, previewsOn, () => true);
  return [on, setPreviews] as const;
}
