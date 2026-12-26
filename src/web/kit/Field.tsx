import { cloneElement, useId, type ReactElement, type ReactNode } from "react";
import { cx } from "./util";

type Control = ReactElement<{
  id?: string;
  "aria-describedby"?: string;
  "aria-invalid"?: boolean;
}>;

/**
 * A labelled form field: its caption (the control's label, and only that), one control (an input or a textarea),
 * then one line under it that says what to type (`hint`) or, while the value
 * can't be used, what to fix (`error`, in its place). The line is tied to the
 * control (aria-describedby), an error marks it invalid (aria-invalid, a
 * danger border), and the caption darkens while the control has the focus.
 *
 * `error` undefined means the field never refuses a value; while it can but
 * doesn't (`false`, `""`, `null`), the line is kept, so an error appearing
 * moves nothing below it.
 */
export function Field({
  label,
  hint,
  error,
  className,
  children,
}: {
  label: ReactNode;
  hint?: ReactNode;
  error?: ReactNode;
  className?: string;
  children: Control;
}) {
  const id = useId(),
    control = children.props.id ?? id,
    line = id + "-line",
    invalid = !!error,
    says = invalid ? error : hint,
    described = [children.props["aria-describedby"], says ? line : undefined]
      .filter(Boolean)
      .join(" ");
  return (
    <div className={cx("hf-field", className)}>
      <label htmlFor={control}>{label}</label>
      {cloneElement(children, {
        id: control,
        "aria-invalid": invalid || undefined,
        "aria-describedby": described || undefined,
      })}
      {(hint !== undefined || error !== undefined) && (
        <small id={line} className={cx("hf-field-line", invalid && "is-error")}>
          {says}
        </small>
      )}
    </div>
  );
}
