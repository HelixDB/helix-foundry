// The site's font, shared by the root layouts (which apply it before first
// paint) and the SPA (which lets the user change it: src/web/shell/font.ts).
// The user picks Helix Mono, the default, or Geist, kept per browser in
// localStorage. data-font on <html> carries Geist, and the font tokens
// (src/web/workspace.css) follow it; without it every role is Helix Mono.

/** What the user chose: Helix Mono for everything, or Geist and Geist Mono. */
export type FontPreference = "helix-mono" | "geist";

export const FONT_KEY = "foundry.font";

/** A stored value as a preference: anything but geist is Helix Mono. */
export const parseFont = (raw: string | null | undefined): FontPreference =>
  raw === "geist" ? raw : "helix-mono";

/**
 * The inline script the root layouts run in <head>, beside THEME_BOOT: a
 * stored Geist sets data-font before anything paints, so no text is drawn
 * in Helix Mono first. Storage can throw (blocked, private mode); then
 * Helix Mono.
 */
export const FONT_BOOT = `try{if(localStorage.getItem(${JSON.stringify(FONT_KEY)})==="geist")document.documentElement.dataset.font="geist"}catch(e){}`;
