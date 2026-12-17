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
 * Helix Mono's two sliders (Settings › Appearance), kept per browser: the
 * width of its letters, the value of its faces' `wdth` axis (100 is the
 * release; src/web/fonts.ts), and its letter spacing in hundredths of an em.
 * A stored value is set on <html> as `variable`, `value / divisor` then
 * `unit`; at `initial` nothing is stored or set, and workspace.css's own
 * defaults (the same values) apply. Geist ignores both.
 */
export type TextSetting = {
  key: string;
  variable: string;
  min: number;
  max: number;
  step: number;
  initial: number;
  divisor: number;
  unit: string;
};
export const TEXT_WIDTH: TextSetting = {
  key: "foundry.text.width",
  variable: "--hf-user-width",
  min: 80,
  max: 110,
  step: 1,
  initial: 96,
  divisor: 1,
  unit: "",
};
export const LETTER_SPACING: TextSetting = {
  key: "foundry.text.spacing",
  variable: "--hf-user-tracking",
  min: -5,
  max: 10,
  step: 0.5,
  initial: -1,
  divisor: 100,
  unit: "em",
};
export const TEXT_SETTINGS = [TEXT_WIDTH, LETTER_SPACING];

/**
 * A stored value as a setting's: a number in its range, on its steps;
 * anything else (none, text, out of range) is its default.
 */
export function parseTextSetting(
  setting: TextSetting,
  raw: string | null | undefined,
): number {
  const value = raw == null || raw.trim() === "" ? NaN : Number(raw);
  if (!(value >= setting.min && value <= setting.max)) return setting.initial;
  return Math.round(value / setting.step) * setting.step;
}

/** A setting's value as its CSS variable holds it. */
export const textSettingCss = (setting: TextSetting, value: number) =>
  `${value / setting.divisor}${setting.unit}`;

/**
 * The inline script the root layouts run in <head>, beside THEME_BOOT: a
 * stored Geist sets data-font, and stored slider values their variables,
 * before anything paints, so no text is drawn otherwise first. Values out
 * of range are left unset. Storage can throw (blocked, private mode); then
 * Helix Mono at its defaults.
 */
export const FONT_BOOT = `try{var s=localStorage,r=document.documentElement;if(s.getItem(${JSON.stringify(FONT_KEY)})==="geist")r.dataset.font="geist";${TEXT_SETTINGS.map(
  (t) =>
    `var v=s.getItem(${JSON.stringify(t.key)}),n=Number(v);if(v!==null&&v.trim()!==""&&n>=${t.min}&&n<=${t.max})r.style.setProperty(${JSON.stringify(t.variable)},n/${t.divisor}+${JSON.stringify(t.unit)});`,
).join("")}}catch(e){}`;
