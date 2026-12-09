import { useState } from "react";
import { cx } from "../kit";
import {
  SIDEBAR_WIDTH_MAX,
  SIDEBAR_WIDTH_MIN,
  clampSidebarWidth,
  nextSidebarWidth,
} from "./sidebar-width";

/**
 * The sidebar's right edge as a handle (sidebar-width.ts): a pointer or a
 * finger drags it, the arrow keys move it by 16 (64 with Shift), Home and
 * End to the bounds, and a double-click puts it back at its default
 * (`onReset`). It sits on the edge of the element it is placed in, which
 * must be positioned.
 */
export function WidthHandle({
  width,
  onChange,
  onReset,
}: {
  width: number;
  onChange: (width: number) => void;
  onReset: () => void;
}) {
  const [drag, setDrag] = useState<{ x: number; from: number } | null>(null);
  return (
    <div
      role="separator"
      className={cx("hf-width-handle", drag && "is-dragging")}
      aria-orientation="vertical"
      aria-label="Resize sidebar"
      aria-valuemin={SIDEBAR_WIDTH_MIN}
      aria-valuemax={SIDEBAR_WIDTH_MAX}
      aria-valuenow={width}
      tabIndex={0}
      onPointerDown={(event) => {
        if (event.button !== 0) return;
        event.preventDefault();
        event.currentTarget.setPointerCapture(event.pointerId);
        setDrag({ x: event.clientX, from: width });
      }}
      onPointerMove={(event) => {
        if (drag)
          onChange(clampSidebarWidth(drag.from + event.clientX - drag.x));
      }}
      onLostPointerCapture={() => setDrag(null)}
      onDoubleClick={onReset}
      onKeyDown={(event) => {
        const to = nextSidebarWidth(event.key, event.shiftKey, width);
        if (to === null) return;
        event.preventDefault();
        onChange(to);
      }}
    />
  );
}
