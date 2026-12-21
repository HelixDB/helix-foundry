// How a keyboard shortcut is written and spoken, in one place
// (.agents/skills/focus-flow): `mod` is ⌘ on Apple devices and Ctrl
// elsewhere, and every chip shows the computer's own names, "⌘K" and "⇧⌘Z"
// on a Mac, "Ctrl+K" and "Ctrl+Shift+Z" elsewhere. Combos are written
// "mod+K", "shift+mod+Z", "Enter", "?": modifiers first, joined by "+".

/** Whether this is an Apple device, whose primary modifier is ⌘. */
export const isMac = () =>
  typeof navigator !== "undefined" &&
  /Mac|iPhone|iPad|iPod/.test(navigator.platform || navigator.userAgent);

const MODIFIERS = ["ctrl", "alt", "shift", "mod"] as const;
type Modifier = (typeof MODIFIERS)[number];
const MAC_GLYPH: Record<Modifier, string> = {
  ctrl: "⌃",
  alt: "⌥",
  shift: "⇧",
  mod: "⌘",
};
const OTHER_NAME: Record<Modifier, string> = {
  ctrl: "Ctrl",
  alt: "Alt",
  shift: "Shift",
  mod: "Ctrl",
};
// Keys with a glyph on a Mac, and a name everywhere else.
const MAC_KEY: Record<string, string> = {
  Enter: "↵",
  Escape: "Esc",
  ArrowUp: "↑",
  ArrowDown: "↓",
  ArrowLeft: "←",
  ArrowRight: "→",
  Backspace: "⌫",
};
const OTHER_KEY: Record<string, string> = {
  Escape: "Esc",
  ArrowUp: "↑",
  ArrowDown: "↓",
  ArrowLeft: "←",
  ArrowRight: "→",
};

function parse(combo: string) {
  const parts = combo.split("+"),
    // "mod++" is the plus key itself.
    key = combo.endsWith("++") ? "+" : parts.at(-1)!,
    mods = new Set(
      parts
        .slice(0, combo.endsWith("++") ? -2 : -1)
        .map((m) => m.toLowerCase())
        .filter((m): m is Modifier => MODIFIERS.includes(m as Modifier)),
    );
  return { key: key.length === 1 ? key.toUpperCase() : key, mods };
}

/**
 * A combo as this computer names it.
 *
 * @example formatKeys("mod+K", true) // "⌘K"
 * @example formatKeys("shift+mod+Z", false) // "Ctrl+Shift+Z"
 */
export function formatKeys(combo: string, mac = isMac()) {
  const { key, mods } = parse(combo);
  // Macs order ⌃⌥⇧⌘; elsewhere Ctrl, Alt, Shift.
  const order: Modifier[] = mac
    ? ["ctrl", "alt", "shift", "mod"]
    : ["mod", "ctrl", "alt", "shift"];
  const named = [
    ...new Set(
      order
        .filter((m) => mods.has(m))
        .map((m) => (mac ? MAC_GLYPH : OTHER_NAME)[m]),
    ),
  ];
  const shown = (mac ? MAC_KEY : OTHER_KEY)[key] ?? key;
  return mac ? named.join("") + shown : [...named, shown].join("+");
}

/**
 * A combo as aria-keyshortcuts writes it: `mod` as both Meta and Control,
 * so a reader says it on any computer.
 *
 * @example ariaKeys("mod+K") // "Meta+K Control+K"
 * @example ariaKeys("shift+Z") // "Shift+Z"
 */
export function ariaKeys(combo: string) {
  const { key, mods } = parse(combo),
    rest = (["ctrl", "alt", "shift"] as const)
      .filter((m) => mods.has(m))
      .map((m) => ({ ctrl: "Control", alt: "Alt", shift: "Shift" })[m]),
    one = (primary?: string) =>
      [...(primary ? [primary] : []), ...rest, key].join("+");
  return mods.has("mod") ? `${one("Meta")} ${one("Control")}` : one();
}
