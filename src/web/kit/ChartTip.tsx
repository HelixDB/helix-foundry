// A chart's tooltip (recharts' Tooltip `content`), one look for every chart:
// what it is about as a muted header, then a row per value, the value first
// in tabular figures, the series' name after it, and a short line key in the
// series' colour (a token: "var(--hf-chart-1)"). `note` says what a click
// does. It is data only; how it moves is useChartMotion's `tip`.

export type ChartTipRow = {
  key: string;
  label: string;
  value: string;
  swatch?: string;
};

export function ChartTip({
  title,
  rows,
  note,
}: {
  title?: string;
  rows: ChartTipRow[];
  note?: string;
}) {
  return (
    <div className="hf-chart-tip">
      {title && <span className="hf-chart-tip-title">{title}</span>}
      {rows.map((r) => (
        <span key={r.key} className="hf-chart-tip-row">
          <i
            className="hf-chart-tip-key"
            style={r.swatch ? { background: r.swatch } : undefined}
            aria-hidden
          />
          <strong>{r.value}</strong>
          <span>{r.label}</span>
        </span>
      ))}
      {note && <span className="hf-chart-tip-note">{note}</span>}
    </div>
  );
}
