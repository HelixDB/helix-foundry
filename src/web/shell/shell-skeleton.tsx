import type { CSSProperties } from "react";
import { Skeleton, SkeletonText, readStorage } from "../kit";
import { SIDEBAR_WIDTH_KEY, storedSidebarWidth } from "./sidebar-width";

// The shell's shape while the session, the workspaces and the workspace
// open are read: the sidebar at this browser's width beside a page's
// skeleton, so the app opens on one frame that fills in, never three
// spinners in a row. Its bones fade in only after 300ms (kit.css), so a
// quick start shows the empty frame alone.
export function ShellSkeleton() {
  const width = storedSidebarWidth(readStorage(SIDEBAR_WIDTH_KEY, ""));
  return (
    <div
      className="hf-shell hf-shell-skeleton"
      style={{ "--hf-sidebar-width": `${width}px` } as CSSProperties}
      role="status"
      aria-label="Loading Helix Foundry"
    >
      <div className="hf-sidebar" aria-hidden>
        <div className="hf-shell-skeleton-rows">
          <Skeleton width={112} height={16} />
          <Skeleton width="72%" height={24} />
          {[64, 88, 72, 96, 80].map((w, i) => (
            <span key={i} className="hf-shell-skeleton-row">
              <Skeleton width={18} height={18} radius={5} />
              <Skeleton width={w} height={12} />
            </span>
          ))}
        </div>
      </div>
      <div className="hf-main-col" aria-hidden>
        <div className="hf-mobile-bar">
          <Skeleton width={120} height={16} />
        </div>
        <div className="hf-main">
          <div className="hf-page hf-page--default">
            <Skeleton width="36%" height={28} />
            <SkeletonText lines={5} />
          </div>
        </div>
      </div>
    </div>
  );
}
