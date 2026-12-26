import { formatDate } from "../../kit";
import { valueText } from "./model";

/**
 * A property's value as a page shows it: a date or datetime prop (by its
 * declared type) as a <time> in words, a datetime in the reader's zone to
 * the second with its offset ("Mar 14, 2026, 9:30:00 AM GMT+1"), the stored
 * value as its title for copying; anything else as valueText says it.
 */
export function PropValue({ value, type }: { value: unknown; type?: string }) {
  if ((type === "datetime" || type === "date") && typeof value === "string")
    return (
      <time dateTime={value} title={value}>
        {formatDate(value, type === "datetime", {
          year: "always",
          zone: true,
          seconds: true,
        })}
      </time>
    );
  return valueText(value);
}
