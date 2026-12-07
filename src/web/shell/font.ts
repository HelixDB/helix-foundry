import { useSyncExternalStore } from "react";
import { FONT_KEY, parseFont, type FontPreference } from "../../shared/font";
import { writeStorage } from "../kit/util";

// Changing the font, and following it in what draws its own text. The
// layouts apply the stored choice before first paint (FONT_BOOT in
// src/shared/font.ts); CSS follows data-font by itself.

export type { FontPreference };
export const fontOptions: { value: FontPreference; label: string }[] = [
  { value: "helix-mono", label: "Helix Mono" },
  { value: "geist", label: "Geist" },
];

/** Stores a preference. Helix Mono is the default, so it clears the key. */
export const writeFont = (preference: FontPreference) =>
  writeStorage(FONT_KEY, preference === "helix-mono" ? null : preference);

/** Puts a preference on <html>. */
export function applyFont(preference: FontPreference) {
  const root = document.documentElement;
  if (preference === "helix-mono") delete root.dataset.font;
  else root.dataset.font = preference;
}

// The choice on <html>, kept by one watcher of data-font: for the page and
// menus that offer it, and for what draws its own text (the explorer's
// canvas).
let chosen: FontPreference = "helix-mono";
let watching = false;
const listeners = new Set<() => void>();
const readChosen = () => parseFont(document.documentElement.dataset.font);
function watch() {
  if (watching) return;
  watching = true;
  chosen = readChosen();
  new MutationObserver(() => {
    const next = readChosen();
    if (next === chosen) return;
    chosen = next;
    listeners.forEach((listener) => listener());
  }).observe(document.documentElement, {
    attributes: true,
    attributeFilter: ["data-font"],
  });
  // A choice made in another tab applies here too (main.tsx starts this
  // watcher on every page); storage cleared there is Helix Mono.
  window.addEventListener("storage", (e) => {
    if (e.key === FONT_KEY || e.key === null)
      applyFont(parseFont(e.newValue));
  });
}

/** The font the page shows; Helix Mono where there is no document. */
export function currentFont(): FontPreference {
  if (typeof document === "undefined") return "helix-mono";
  watch();
  return chosen;
}

/** Calls `listener` whenever the font changes; returns the unsubscribe. */
export function subscribeFont(listener: () => void): () => void {
  if (typeof document === "undefined") return () => {};
  watch();
  listeners.add(listener);
  return () => void listeners.delete(listener);
}

/**
 * The choice and a setter that stores and applies it. Every place offering
 * it shows the same choice, also one made in another tab.
 */
export function useFont() {
  const font = useSyncExternalStore(
    subscribeFont,
    currentFont,
    () => "helix-mono" as const,
  );
  return [
    font,
    (next: FontPreference) => {
      writeFont(next);
      applyFont(next);
    },
  ] as const;
}
