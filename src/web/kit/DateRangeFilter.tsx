import { useEffect, useId, useRef, useState } from "react";
import { ChevronDown } from "lucide-react";
import {
  DATE_PRESETS,
  dayOf,
  ordered,
  presetOf,
  presetRange,
  rangeSummary,
  rangeText,
  zoneText,
  type DayRange,
} from "./date-range";
import { usePlacement, useShown } from "./Menu";
import { cx } from "./util";

/**
 * A range of days for a filter bar, in a FilterSelect's pill: it reads as
 * the preset it matches ("Last 7 days") or the range ("Dec 1 – 14"), and
 * opens a panel of presets that end today (each pressed while the range is
 * its own, however it was chosen), From and To date fields, and a summary
 * of the range, its length and the zone its days are counted in. Days are
 * "YYYY-MM-DD" in the viewer's zone; none goes before `min` or after today.
 */
export function DateRangeFilter({
  label,
  value,
  onChange,
  min,
}: {
  label: string;
  value: DayRange;
  onChange: (range: DayRange) => void;
  // The first day there is to read: presets stop there.
  min?: string;
}) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null),
    button = useRef<HTMLButtonElement>(null),
    panel = useRef<HTMLDivElement>(null);
  const id = useId();
  const shown = useShown(open, panel);
  usePlacement(shown, button, panel, "start", "bottom");
  const now = new Date(),
    today = dayOf(now),
    preset = presetOf(value, today, min);
  const text = preset
    ? DATE_PRESETS.find((p) => p.id === preset)!.label
    : rangeText(value, today);
  useEffect(() => {
    if (!open) return;
    // The current preset, else the first: one selector list would match the
    // first button whichever is pressed.
    (
      panel.current?.querySelector<HTMLElement>('[aria-pressed="true"]') ??
      panel.current?.querySelector<HTMLElement>("button")
    )?.focus();
    const outside = (e: PointerEvent) => {
      if (!root.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("pointerdown", outside);
    return () => document.removeEventListener("pointerdown", outside);
  }, [open]);
  const close = (refocus = true) => {
    setOpen(false);
    if (refocus) button.current?.focus();
  };
  const { from, to } = ordered(value);
  return (
    <div
      ref={root}
      className="hf-filter-select hf-date-range"
      // Focus moved on to something else (Tab past the panel) closes it;
      // a click that focuses nothing (Safari's buttons) doesn't.
      onBlur={() =>
        requestAnimationFrame(() => {
          const at = document.activeElement;
          if (at && at !== document.body && !root.current?.contains(at))
            setOpen(false);
        })
      }
    >
      <span className="hf-filter-label" aria-hidden>
        {label}
      </span>
      <button
        ref={button}
        type="button"
        aria-label={`${label}: ${text}`}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        className="hf-select-trigger"
        onClick={() => setOpen((v) => !v)}
      >
        <span className="hf-select-value">{text}</span>
        <ChevronDown size={15} aria-hidden />
      </button>
      {shown && (
        <div
          ref={panel}
          id={id}
          role="dialog"
          aria-label={label}
          popover="manual"
          className={cx("hf-menu-popover", "hf-date-panel", "is-start")}
          onKeyDown={(e) => {
            if (e.key !== "Escape") return;
            e.preventDefault();
            e.stopPropagation();
            close();
          }}
        >
          <div className="hf-date-presets" role="group" aria-label="Presets">
            {DATE_PRESETS.map((p) => (
              <button
                key={p.id}
                type="button"
                aria-pressed={p.id === preset}
                className="hf-date-preset"
                onClick={() => {
                  onChange(presetRange(p.id, today, min));
                  close();
                }}
              >
                {p.label}
              </button>
            ))}
          </div>
          <div className="hf-date-fields">
            <label>
              <span>From</span>
              <input
                type="date"
                aria-label="From"
                value={value.from}
                min={min}
                max={value.to || today}
                onChange={(e) => onChange({ ...value, from: e.target.value })}
              />
            </label>
            <label>
              <span>To</span>
              <input
                type="date"
                aria-label="To"
                value={value.to}
                min={value.from || min}
                max={today}
                onChange={(e) => onChange({ ...value, to: e.target.value })}
              />
            </label>
          </div>
          <p className="hf-date-summary" aria-live="polite">
            {rangeSummary(
              { from, to },
              today,
              zoneText(now, Intl.DateTimeFormat().resolvedOptions().timeZone),
            )}
          </p>
        </div>
      )}
    </div>
  );
}
