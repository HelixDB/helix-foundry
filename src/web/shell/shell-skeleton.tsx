import { useState, type CSSProperties } from "react";
import { Skeleton, SkeletonText, readStorage } from "../kit";
import { SIDEBAR_WIDTH_KEY, storedSidebarWidth } from "./sidebar-width";

// The shell's shape while the app's code, the session, the workspaces and
// the workspace open are read: the sidebar at this browser's width
// (SIDEBAR_WIDTH_BOOT) beside a page's skeleton, so the app opens on one
// frame that fills in, never three spinners in a row. The first is in the
// page's HTML, before any script. Its bones fade in only after 300ms
// (kit.css), so a quick start shows the empty frame alone; each skeleton
// after the first carries on from the one it replaces, as far into the fade.

/** Whether the page at `path` opens on the shell: all but the gate pages. */
export const opensShell = (path: string) =>
  !/^\/(login|workspaces)(\/|$)/.test(path);

// How long the bones on screen have shown, in milliseconds: their skeleton's
// age as it took over, and its own animation's time since. The main column's:
// a phone hides the sidebar's, which then animate nothing.
function shownFor() {
  const frame = document.querySelector<HTMLElement>(".hf-shell-skeleton"),
    own = frame
      ?.querySelector(".hf-main .hf-skeleton")
      ?.getAnimations?.()[0]?.currentTime;
  return own === undefined || own === null
    ? 0
    : parseFloat(frame!.style.getPropertyValue(AGE)) + Number(own);
}
const AGE = "--hf-skeleton-age";

/** `first` is the one in the page's HTML, which React then hydrates as is. */
export function ShellSkeleton({ first = false }: { first?: boolean }) {
  // The app's own reads the width kept now, which the reader may have changed
  // since the page's boot script set it.
  const [style] = useState(() =>
    first
      ? { [AGE]: "0ms" }
      : {
          [AGE]: `${shownFor()}ms`,
          "--hf-sidebar-width": `${storedSidebarWidth(readStorage(SIDEBAR_WIDTH_KEY, ""))}px`,
        },
  );
  return (
    <div
      className="hf-shell hf-shell-skeleton"
      style={style as CSSProperties}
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

/** What the page at `path` shows until it is known who is signed in. */
export function Opening({ path, first }: { path: string; first?: boolean }) {
  return (
    <div className="hf-app">
      {opensShell(path) && <ShellSkeleton first={first} />}
    </div>
  );
}
