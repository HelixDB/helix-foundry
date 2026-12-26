import { describe, expect, it } from "vitest";
import { composing } from "../../src/web/ui";

describe("composing", () => {
  it("is a composition while the IME says so", () => {
    expect(composing({ nativeEvent: { isComposing: true }, keyCode: 13 })).toBe(
      true,
    );
  });
  it("is WebKit's Enter that ends one (keyCode 229)", () => {
    expect(
      composing({ nativeEvent: { isComposing: false }, keyCode: 229 }),
    ).toBe(true);
  });
  it("is no composition for a plain Enter", () => {
    expect(
      composing({ nativeEvent: { isComposing: false }, keyCode: 13 }),
    ).toBe(false);
  });
});
