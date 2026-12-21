import { useState, type CSSProperties, type ReactNode } from "react";
import { Inbox, type LucideIcon } from "lucide-react";
import { Illustration, type IllustrationName } from "./illustrations";
import { cx } from "./util";

/**
 * What a place shows while it holds nothing. A first run, a wait or a
 * caught-up state may carry an `illustration` (a line drawing of what will
 * be here) in place of the icon, at `md` and `lg`; `sm` states and every
 * error keep an icon, so a failure never reads as a fresh start.
 */
export function EmptyState({
  icon: Icon = Inbox,
  illustration,
  title,
  text,
  action,
  size = "md",
  className,
}: {
  icon?: LucideIcon;
  illustration?: IllustrationName;
  title: ReactNode;
  text?: ReactNode;
  // Buttons or links; several are laid out in a row.
  action?: ReactNode;
  size?: "sm" | "md" | "lg";
  className?: string;
}) {
  return (
    <div className={cx("hf-empty", `hf-empty--${size}`, className)}>
      {illustration && size !== "sm" ? (
        <Illustration
          name={illustration}
          height={size === "lg" ? 90 : 72}
          className="hf-empty-art"
        />
      ) : (
        <div className="hf-empty-icon" aria-hidden>
          <Icon size={size === "sm" ? 18 : 22} />
        </div>
      )}
      <h3>{title}</h3>
      {text && <p>{text}</p>}
      {action && <div className="hf-empty-action">{action}</div>}
    </div>
  );
}

// A titled region of a page, without a surface.
export function Section({
  title,
  description,
  actions,
  id,
  className,
  children,
}: {
  title?: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  id?: string;
  className?: string;
  children: ReactNode;
}) {
  return (
    <section
      className={cx("hf-section", className)}
      aria-labelledby={title && id ? id + "-title" : undefined}
    >
      {(title || actions) && (
        <div className="hf-section-head">
          <div>
            {title && <h2 id={id ? id + "-title" : undefined}>{title}</h2>}
            {description && <p>{description}</p>}
          </div>
          {actions && <div className="hf-section-actions">{actions}</div>}
        </div>
      )}
      {children}
    </section>
  );
}

// A raised card surface with an optional header and footer.
export function Panel({
  title,
  subtitle,
  actions,
  footer,
  padded = true,
  className,
  style,
  children,
}: {
  title?: ReactNode;
  subtitle?: ReactNode;
  actions?: ReactNode;
  footer?: ReactNode;
  padded?: boolean;
  className?: string;
  style?: CSSProperties;
  children: ReactNode;
}) {
  return (
    <div className={cx("hf-panel", className)} style={style}>
      {(title || actions) && (
        <div className="hf-panel-head">
          <div>
            {title && <h3>{title}</h3>}
            {subtitle && <p>{subtitle}</p>}
          </div>
          {actions && <div className="hf-panel-actions">{actions}</div>}
        </div>
      )}
      <div className={cx("hf-panel-body", padded && "is-padded")}>
        {children}
      </div>
      {footer && <div className="hf-panel-foot">{footer}</div>}
    </div>
  );
}

export type KeyValueItem = {
  label: ReactNode;
  value: ReactNode;
  mono?: boolean;
  hint?: ReactNode;
};
export function KeyValue({
  items,
  columns = 1,
  className,
}: {
  items: KeyValueItem[];
  columns?: 1 | 2 | 3;
  className?: string;
}) {
  return (
    <dl className={cx("hf-kv", `hf-kv--${columns}`, className)}>
      {items.map((item, i) => (
        <div key={i} className="hf-kv-row">
          <dt>{item.label}</dt>
          <dd className={item.mono ? "hf-mono" : undefined}>
            {item.value === null ||
            item.value === undefined ||
            item.value === "" ? (
              <span className="hf-kv-empty">—</span>
            ) : (
              item.value
            )}
            {item.hint && <small>{item.hint}</small>}
          </dd>
        </div>
      ))}
    </dl>
  );
}

/**
 * A bone of a loading state. Without a height it is one line of text: a
 * line box of the text's height with a rounded bar in it, so it sits where
 * the words will. With one, it is a box (a chart, a card, an avatar).
 */
export function Skeleton({
  width,
  height,
  radius,
  className,
}: {
  width?: number | string;
  height?: number | string;
  radius?: number;
  className?: string;
}) {
  // Every bone starts its sweep at the same point of the cycle, however late
  // it mounts, so the band crosses them all as one.
  const [at] = useState(() => `${-Math.round(performance.now() % 1600)}ms`);
  return (
    <span
      aria-hidden
      className={cx(
        "hf-skeleton",
        height === undefined && "is-line",
        className,
      )}
      style={
        {
          width,
          height,
          borderRadius: radius,
          "--hf-sheen-at": at,
        } as CSSProperties
      }
    />
  );
}
// Lines of text loading: N lines are N line heights, the last one shorter.
export function SkeletonText({ lines = 3 }: { lines?: number }) {
  return (
    <div className="hf-skeleton-text" role="status" aria-label="Loading">
      {Array.from({ length: lines }, (_, i) => (
        <Skeleton key={i} />
      ))}
    </div>
  );
}
