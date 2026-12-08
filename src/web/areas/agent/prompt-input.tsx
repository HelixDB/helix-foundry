import {
  useLayoutEffect,
  type RefObject,
  type TextareaHTMLAttributes,
} from "react";
import { promptHeight } from "./model";

/**
 * A textarea that grows with its text from `minRows` to `maxRows` lines,
 * then scrolls down, never sideways (promptHeight): Founder's composer's
 * and the Analyst's. It sets its own height, so a long placeholder (a
 * suggestion previewed) never moves the page.
 */
export function PromptInput({
  value,
  minRows,
  maxRows,
  inputRef,
  ...rest
}: {
  value: string;
  minRows: number;
  maxRows: number;
  inputRef: RefObject<HTMLTextAreaElement | null>;
} & Omit<TextareaHTMLAttributes<HTMLTextAreaElement>, "value" | "rows">) {
  useLayoutEffect(() => {
    const el = inputRef.current;
    if (!el) return;
    const fit = () => {
      const style = getComputedStyle(el);
      el.style.height = "auto";
      const { height, scrolls } = promptHeight({
        line: parseFloat(style.lineHeight) || 22,
        padding: parseFloat(style.paddingTop) + parseFloat(style.paddingBottom),
        content: el.scrollHeight,
        minRows,
        maxRows,
      });
      el.style.height = `${height}px`;
      el.style.overflowY = scrolls ? "auto" : "hidden";
    };
    fit();
    if (typeof ResizeObserver === "undefined") return;
    // A new width rewraps the text.
    let width = el.clientWidth;
    const observer = new ResizeObserver(() => {
      if (width === el.clientWidth) return;
      width = el.clientWidth;
      fit();
    });
    observer.observe(el);
    return () => observer.disconnect();
  }, [value, minRows, maxRows]);
  return <textarea {...rest} ref={inputRef} rows={minRows} value={value} />;
}
