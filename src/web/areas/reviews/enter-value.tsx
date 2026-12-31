import { useState } from "react";
import type { FoundryPropValue } from "../../../shared/wfe";
import { Button, Field, Select } from "../../kit";
import { typedValue } from "./model";

// What each property type is typed as, said under the field.
const HINT: Record<string, string> = {
  integer: "A whole number.",
  float: "A number.",
  date: "A year, month or day, such as 2026, 2026-03 or 2026-03-14.",
  datetime: "A date and time, such as 2026-03-14T08:30:00Z.",
};

/**
 * Enters a value other than the one a held value's card shows, typed as the
 * property's declared `type`; nothing where the version doesn't say it.
 */
export function EnterValue({
  type,
  disabled,
  onEnter,
}: {
  type: string | undefined;
  disabled?: boolean;
  onEnter: (value: FoundryPropValue) => void;
}) {
  const [raw, setRaw] = useState("");
  const [refused, setRefused] = useState(false);
  if (!type) return null;
  const label = "Or enter the right value";
  return (
    <form
      className="rv-enter"
      onSubmit={(e) => {
        e.preventDefault();
        const value = typedValue(type, raw);
        setRefused(!value);
        if (value && !disabled) onEnter(value);
      }}
    >
      {type === "boolean" ? (
        <label className="hf-field">
          <span>{label}</span>
          <Select
            label={label}
            value={raw}
            disabled={disabled}
            onChange={setRaw}
            options={[
              { value: "true", label: "Yes" },
              { value: "false", label: "No" },
            ]}
          />
        </label>
      ) : (
        <Field
          label={label}
          hint={HINT[type] ?? ""}
          error={refused && `That isn’t a value it takes. ${HINT[type] ?? ""}`}
        >
          <input
            value={raw}
            disabled={disabled}
            autoComplete="off"
            onChange={(e) => {
              setRaw(e.target.value);
              setRefused(false);
            }}
          />
        </Field>
      )}
      <Button type="submit" size="sm" disabled={disabled || !raw.trim()}>
        Use this value
      </Button>
    </form>
  );
}
