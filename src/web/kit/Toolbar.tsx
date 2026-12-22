import { useRef, type InputHTMLAttributes, type ReactNode } from "react";
import { Search, X } from "lucide-react";
import { Select, type SelectOption } from "./Menu";
import { cx } from "./util";

// A horizontal row of controls; wraps on small screens.
export function Toolbar({
  children,
  className,
  sticky,
}: {
  children: ReactNode;
  className?: string;
  // Sticks to the top of the scrolling page.
  sticky?: boolean;
}) {
  return (
    <div className={cx("hf-toolbar", sticky && "is-sticky", className)}>
      {children}
    </div>
  );
}
export const ToolbarSpacer = () => <span className="hf-toolbar-spacer" />;

export function SearchInput({
  value,
  onChange,
  label = "Search",
  placeholder = "Search",
  className,
  ...rest
}: {
  value: string;
  onChange: (value: string) => void;
  label?: string;
  placeholder?: string;
  className?: string;
} & Omit<
  InputHTMLAttributes<HTMLInputElement>,
  "value" | "onChange" | "className"
>) {
  const input = useRef<HTMLInputElement>(null);
  return (
    <div className={cx("hf-search", className)}>
      <Search size={15} aria-hidden />
      <input
        ref={input}
        type="search"
        aria-label={label}
        placeholder={placeholder}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        {...rest}
      />
      {value && (
        <button
          type="button"
          aria-label="Clear search"
          // The button goes with the text: the focus waits in the field for
          // the next query rather than falling out of the page.
          onClick={() => {
            input.current?.focus();
            onChange("");
          }}
        >
          <X size={14} aria-hidden />
        </button>
      )}
    </div>
  );
}

// A labelled Select for filters.
export function FilterSelect<V extends string>({
  label,
  value,
  onChange,
  options,
  className,
  align,
  compactLabel,
}: {
  label: string;
  value: V;
  onChange: (value: V) => void;
  options: readonly SelectOption<V>[];
  className?: string;
  // Select's: the edge of the pill its list lines up with.
  align?: "start" | "end";
  // On a phone the label is read, not shown, so the value keeps the room:
  // only for a picker whose value names itself (an ontology, a load), never
  // one that can read "Any".
  compactLabel?: boolean;
}) {
  return (
    <label
      className={cx(
        "hf-filter-select",
        compactLabel && "is-compact-label",
        className,
      )}
    >
      <span className="hf-filter-label">{label}</span>
      <Select
        label={label}
        value={value}
        onChange={onChange}
        options={options}
        align={align}
      />
    </label>
  );
}

// Single-choice segmented control (radio group).
export function Segmented({
  label,
  value,
  onChange,
  options,
}: {
  label: string;
  value: string;
  onChange: (value: string) => void;
  // A disabled option shows, and says why in its `title`.
  options: {
    value: string;
    label: ReactNode;
    count?: number;
    disabled?: boolean;
    title?: string;
  }[];
}) {
  return (
    <div className="hf-segmented" role="radiogroup" aria-label={label}>
      {options.map((o) => (
        <button
          key={o.value}
          type="button"
          role="radio"
          aria-checked={o.value === value}
          className={o.value === value ? "is-active" : undefined}
          disabled={o.disabled}
          title={o.title}
          onClick={() => onChange(o.value)}
        >
          {o.label}
          {o.count !== undefined && <span>{o.count}</span>}
        </button>
      ))}
    </div>
  );
}

// Search plus filters plus trailing actions, with an optional result count.
export function FilterBar({
  search,
  children,
  actions,
  count,
  className,
}: {
  search?: {
    value: string;
    onChange: (value: string) => void;
    placeholder?: string;
    label?: string;
  };
  // Filter controls: <FilterSelect/>, <Segmented/>, chips...
  children?: ReactNode;
  actions?: ReactNode;
  // e.g. "24 of 120 datasets"
  count?: ReactNode;
  className?: string;
}) {
  return (
    <Toolbar className={cx("hf-filterbar", className)}>
      {search && (
        <SearchInput
          value={search.value}
          onChange={search.onChange}
          placeholder={search.placeholder}
          label={search.label || search.placeholder || "Search"}
        />
      )}
      {children}
      <ToolbarSpacer />
      {count !== undefined && (
        <span className="hf-filterbar-count">{count}</span>
      )}
      {actions}
    </Toolbar>
  );
}
