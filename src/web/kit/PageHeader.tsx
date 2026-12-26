import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { ChevronRight } from "lucide-react";
import { useTitle } from "./hooks";
import { Skeleton } from "./Layout";
import { cx } from "./util";

export type Crumb = { label: ReactNode; to?: string };
export type PageWidth = "narrow" | "default" | "wide" | "full";

// Standard page container: consistent gutters and max width inside the shell.
export function Page({
  width = "default",
  className,
  children,
}: {
  width?: PageWidth;
  className?: string;
  children: ReactNode;
}) {
  return (
    <div className={cx("hf-page", `hf-page--${width}`, className)}>
      {children}
    </div>
  );
}

export function Breadcrumbs({ items }: { items: Crumb[] }) {
  return (
    <nav aria-label="Breadcrumb" className="hf-breadcrumbs">
      <ol>
        {items.map((c, i) => (
          <li key={i}>
            {c.to && i < items.length - 1 ? (
              <Link to={c.to}>{c.label}</Link>
            ) : (
              <span aria-current={i === items.length - 1 ? "page" : undefined}>
                {c.label}
              </span>
            )}
            {i < items.length - 1 && <ChevronRight size={12} aria-hidden />}
          </li>
        ))}
      </ol>
    </nav>
  );
}

// While the page's data loads, its header keeps its place: the breadcrumbs
// and any parts already known stay, the title (unless given, e.g. a name a
// list already holds) draws as one skeleton line at the heading's height,
// and with `subtitle` (the lines it wraps to), `meta` or `actions` their
// lines and row are held too, so nothing moves when the page arrives.
export type HeaderLoading =
  | true
  | { subtitle?: 1 | 2; meta?: boolean; actions?: boolean };

type HeaderTitle =
  | { title: ReactNode; loading?: false }
  | { title?: ReactNode; loading: HeaderLoading };

export function PageHeader({
  title,
  loading,
  subtitle,
  breadcrumbs,
  actions,
  tabs,
  eyebrow,
  icon,
  meta,
  documentTitle,
  className,
}: HeaderTitle & {
  subtitle?: ReactNode;
  breadcrumbs?: Crumb[];
  // Buttons on the right (wrap under the title on small screens).
  actions?: ReactNode;
  // Usually a <Tabs/>; rendered under the header with a divider.
  tabs?: ReactNode;
  eyebrow?: ReactNode;
  // Leading visual, e.g. a <SourceLogo/> or an icon tile.
  icon?: ReactNode;
  // A row of small facts under the subtitle (badges, counts, timestamps).
  meta?: ReactNode;
  // Browser tab title; defaults to `title` when it is a string.
  documentTitle?: string;
  className?: string;
}) {
  useTitle(documentTitle ?? (typeof title === "string" ? title : undefined));
  const held = loading === true ? {} : loading || undefined;
  return (
    <header
      className={cx(
        "hf-page-header",
        !!tabs && "has-tabs",
        !!loading && "is-loading",
        className,
      )}
      aria-busy={loading ? true : undefined}
    >
      {breadcrumbs && breadcrumbs.length > 0 && (
        <Breadcrumbs items={breadcrumbs} />
      )}
      <div className="hf-page-header-row">
        <div className="hf-page-header-title">
          {icon && <div className="hf-page-header-icon">{icon}</div>}
          <div>
            {eyebrow && <div className="hf-eyebrow">{eyebrow}</div>}
            <h1>{title ?? <Skeleton width="min(320px, 60vw)" />}</h1>
            {subtitle ? (
              <p className="hf-page-header-subtitle">{subtitle}</p>
            ) : (
              held?.subtitle && (
                <p className="hf-page-header-subtitle">
                  <Skeleton width="min(440px, 70vw)" />
                  {held.subtitle === 2 && (
                    <>
                      <br />
                      <Skeleton width="min(264px, 42vw)" />
                    </>
                  )}
                </p>
              )
            )}
            {meta ? (
              <div className="hf-page-header-meta">{meta}</div>
            ) : (
              held?.meta && (
                <div className="hf-page-header-meta">
                  <Skeleton width={180} />
                </div>
              )
            )}
          </div>
        </div>
        {actions ? (
          <div className="hf-page-header-actions">{actions}</div>
        ) : (
          held?.actions && (
            <div className="hf-page-header-actions is-held" aria-hidden />
          )
        )}
      </div>
      {tabs && <div className="hf-page-header-tabs">{tabs}</div>}
    </header>
  );
}
