import { describe, expect, it } from "vitest";
import {
  SPINNER_DELAY_MS,
  SPINNER_MIN_MS,
  spinnerWait,
} from "@/web/kit/Button";

// A busy button's spinner: shown only once the work has run 100 ms, then
// kept at least 500 ms, so a fast answer never flashes it.
describe("spinnerWait", () => {
  it("waits the delay before showing a spinner for pending work", () => {
    expect(spinnerWait(true, null, 0)).toBe(SPINNER_DELAY_MS);
  });
  it("leaves a shown spinner alone while the work is pending", () => {
    expect(spinnerWait(true, 1_000, 5_000)).toBeNull();
  });
  it("does nothing when the work ended before the spinner showed", () => {
    expect(spinnerWait(false, null, 0)).toBeNull();
  });
  it("keeps a shown spinner to its minimum", () => {
    expect(spinnerWait(false, 1_000, 1_200)).toBe(SPINNER_MIN_MS - 200);
  });
  it("hides it at once once the minimum has passed", () => {
    expect(spinnerWait(false, 1_000, 1_000 + SPINNER_MIN_MS)).toBe(0);
    expect(spinnerWait(false, 1_000, 9_000)).toBe(0);
  });
});
