import { useSyncExternalStore } from "react";
import { readStorage, writeStorage } from "../kit/util";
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
const read = () => parsePreviews(readStorage(PREVIEWS_KEY, ""));

/** Whether previews are on, and a setter that stores it. On by default. */
export function usePreviewsSetting() {
  const on = useSyncExternalStore(subscribe, read, () => true);
  return [
    on,
    (next: boolean) => {
      // On is the default, so it clears the key.
      writeStorage(PREVIEWS_KEY, next ? null : "off");
      notify();
    },
  ] as const;
}
