import { useLayoutEffect, useRef } from "react";
import { reducedMotion } from "./motion";
import { rollPlan, rollsUp } from "./roll";
import { cx, formatNumber } from "./util";

// A number people watch change (a count of cards left, a badge, a figure a
// job's end updates), odometer-style (.agents/skills/text-motion): only the
// digits that changed roll in their slot, up when the number grew and down
// when it shrank, 30ms apart from the right; a new digit grows in and a
// dropped one shrinks out. The first value, and every change under reduced
// motion, is drawn in place. Figures are tabular, so the width never jitters.
//
// The text is read once, from a visually hidden copy: the glyphs are drawn
// by CSS (kit.css .hf-roll) in an aria-hidden box this component fills
// itself, so neither assistive technology nor textContent sees a digit twice.

const DURATION = 600,
  STAGGER = 30,
  EASE = "cubic-bezier(0.65, 0, 0.25, 1)";

/** A slot's element, for a digit or any other glyph. */
function cell(key: number, char: string) {
  const el = document.createElement("span");
  el.dataset.k = String(key);
  if (/^\d$/.test(char)) {
    el.className = "hf-roll-digit";
    el.dataset.d = char;
    const strip = document.createElement("span");
    strip.className = "hf-roll-strip";
    strip.style.transform = `translateY(${-5 * Number(char)}%)`;
    el.append(strip);
  } else {
    el.className = "hf-roll-char";
    el.dataset.c = char;
  }
  return el;
}

/** Draws `text` into `box` from what it shows (`was`), moving what changed. */
function draw(box: HTMLElement, was: string | null, text: string) {
  const { slots, gone } = rollPlan(was, text);
  const move = was !== null && !reducedMotion() && "animate" in box;
  const up = was === null || rollsUp(was, text);
  const shown = new Map(
    [...box.children]
      .filter((c): c is HTMLElement => !(c as HTMLElement).dataset.gone)
      .map((c) => [Number(c.dataset.k), c]),
  );
  // Leaving glyphs shrink out where they stood; changed ones go right to left.
  const leave = (el: HTMLElement, delay: number) => {
    el.dataset.gone = "1";
    if (!move) return el.remove();
    const width = el.getBoundingClientRect().width;
    el.animate(
      [
        { width: `${width}px`, opacity: 1 },
        { width: "0px", opacity: 0 },
      ],
      { duration: DURATION, easing: EASE, delay, fill: "forwards" },
    ).onfinish = () => el.remove();
  };
  let changed = 0;
  const delay = () => changed++ * STAGGER;
  let after: Element | null = null;
  // Right to left, so each slot goes in before the one right of it.
  for (const slot of [...slots].reverse()) {
    let el = shown.get(slot.key);
    if (slot.move === "enter" || !el) {
      // In before the glyph it replaces leaves: without motion that one is
      // removed at once, so it can't be the place to insert at.
      const fresh = cell(slot.key, slot.char);
      box.insertBefore(fresh, el ?? after);
      if (el) leave(el, delay());
      if (move) {
        const width = fresh.getBoundingClientRect().width;
        fresh.animate(
          [
            { width: "0px", opacity: 0 },
            { width: `${width}px`, opacity: 1 },
          ],
          { duration: DURATION, easing: EASE, delay: delay() },
        );
      }
      el = fresh;
    } else if (slot.move === "roll") {
      el.dataset.d = slot.char;
      const strip = el.firstElementChild as HTMLElement;
      const from = Number(slot.was),
        to = Number(slot.char);
      // Twenty lines, 0–9 twice: 8 → 0 going up passes 9.
      const a = up ? from : from < to ? from + 10 : from,
        b = up ? (to < from ? to + 10 : to) : to;
      const running = strip.getAnimations();
      const start = running.length
        ? getComputedStyle(strip).transform
        : `translateY(${-5 * a}%)`;
      running.forEach((r) => r.cancel());
      strip.style.transform = `translateY(${-5 * to}%)`;
      if (move)
        strip.animate(
          [{ transform: start }, { transform: `translateY(${-5 * b}%)` }],
          { duration: DURATION, easing: EASE, delay: delay() },
        );
    }
    after = el;
  }
  for (const key of gone) {
    const el = shown.get(key);
    if (el) leave(el, delay());
  }
}

/**
 * A number that rolls to its new value. `value` is a number (shown as
 * formatNumber shows it, or with `format`) or text already formatted
 * ("$12.40"); fix its fraction digits so its slots keep their places.
 */
export function RollingNumber({
  value,
  format,
  className,
}: {
  value: number | string;
  format?: Intl.NumberFormatOptions;
  className?: string;
}) {
  const text =
    typeof value === "string"
      ? value
      : format
        ? new Intl.NumberFormat(undefined, format).format(value)
        : formatNumber(value);
  const box = useRef<HTMLSpanElement>(null),
    shown = useRef<string | null>(null);
  useLayoutEffect(() => {
    if (!box.current || shown.current === text) return;
    draw(box.current, shown.current, text);
    shown.current = text;
  }, [text]);
  return (
    <span className={cx("hf-roll", className)}>
      <span className="hf-sr-only">{text}</span>
      <span ref={box} className="hf-roll-glyphs" aria-hidden />
    </span>
  );
}
