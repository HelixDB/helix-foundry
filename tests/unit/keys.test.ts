import { describe, expect, it } from "vitest";
import { ariaKeys, formatKeys } from "@/web/kit/keys";
import { SINGLE_KEYS_KEY, parseSingleKeys } from "@/web/shell/single-keys";

// One way to write and say a shortcut (kit/keys.ts), and the switch that
// turns single-key shortcuts off (shell/single-keys.tsx).

describe("formatKeys", () => {
  it("names a Mac's keys with its glyphs, run together", () => {
    expect(formatKeys("mod+K", true)).toBe("⌘K");
    expect(formatKeys("mod+j", true)).toBe("⌘J");
    expect(formatKeys("shift+mod+Z", true)).toBe("⇧⌘Z");
    expect(formatKeys("mod+shift+Z", true)).toBe("⇧⌘Z");
    expect(formatKeys("mod+Enter", true)).toBe("⌘↵");
    expect(formatKeys("alt+ArrowLeft", true)).toBe("⌥←");
  });

  it("names other computers' keys in words, joined by +", () => {
    expect(formatKeys("mod+K", false)).toBe("Ctrl+K");
    expect(formatKeys("shift+mod+Z", false)).toBe("Ctrl+Shift+Z");
    expect(formatKeys("mod+Enter", false)).toBe("Ctrl+Enter");
    expect(formatKeys("alt+ArrowLeft", false)).toBe("Alt+←");
    expect(formatKeys("mod+ctrl+K", false)).toBe("Ctrl+K");
  });

  it("writes a single key as itself", () => {
    expect(formatKeys("a", false)).toBe("A");
    expect(formatKeys("?", true)).toBe("?");
    expect(formatKeys("]", false)).toBe("]");
    expect(formatKeys("Escape", true)).toBe("Esc");
    expect(formatKeys("mod++", false)).toBe("Ctrl++");
  });
});

describe("ariaKeys", () => {
  it("says mod as both Meta and Control", () => {
    expect(ariaKeys("mod+K")).toBe("Meta+K Control+K");
    expect(ariaKeys("shift+mod+z")).toBe("Meta+Shift+Z Control+Shift+Z");
  });

  it("says other combos once", () => {
    expect(ariaKeys("shift+X")).toBe("Shift+X");
    expect(ariaKeys("Enter")).toBe("Enter");
    expect(ariaKeys("alt+ArrowLeft")).toBe("Alt+ArrowLeft");
  });
});

describe("parseSingleKeys", () => {
  it("is on unless the browser stored off", () => {
    expect(SINGLE_KEYS_KEY).toBe("foundry.shortcuts.single");
    expect(parseSingleKeys("off")).toBe(false);
    for (const raw of [null, undefined, "", "on", "Off"])
      expect(parseSingleKeys(raw)).toBe(true);
  });
});
