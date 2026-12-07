import "./page-preview.css";
import {
  Suspense,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import {
  Link,
  NavigationType,
  UNSAFE_LocationContext,
  UNSAFE_NavigationContext,
} from "react-router-dom";
import { FOUNDER } from "../../shared/deployment";
import { PageVisitContext, PreviewContext, SkeletonText } from "../kit";
import { WorkspaceRoutes } from "../routes";
import { WorkspaceContext, useWorkspace } from "../ui";
import { PanelSlotContext, ShellContext, useShell } from "./context";
import { ChromeBoundary } from "./ErrorBoundary";
import { activeSection, type NavItem } from "./nav";
import {
  placeBeside,
  previewAt,
  previewNavigator,
  type PreviewAt,
} from "./page-preview-model";

// A section's page preview, beside the sidebar's link to it (Sidebar.tsx
// opens it): the section's name and what a click does, over the page the
// link opens, live and in miniature. The page renders from the app's own
// route table, with the app's query cache, so what it reads is what the
// click shows at once. Its address is its own: a redirect moves it, never
// the real one, and it is inert and hidden from assistive tech. Inside,
// usePreview() is true, and every mount-time side effect that would leave a
// trace (the title and recents, what pages store, analytics, dialogs, global
// keys, the shell's panel, toasts) checks it. The card is one link, opening
// the section as its sidebar link does.

const noop = () => {};

// The page's virtual size, drawn at the card's width.
const PAGE_WIDTH = 1280,
  CARD_WIDTH = 360;

/** The section's page, at `to`, in miniature. */
function Miniature({ to }: { to: string }) {
  const outer = useContext(UNSAFE_NavigationContext),
    workspace = useWorkspace(),
    shell = useShell();
  const [at, setAt] = useState<PreviewAt>(() => previewAt(to));
  const navigation = useMemo(
    () => ({ ...outer, navigator: previewNavigator(outer.navigator, setAt) }),
    [outer],
  );
  const location = useMemo(
    () => ({
      location: { ...at, state: null, key: "preview" },
      navigationType: NavigationType.Pop,
    }),
    [at],
  );
  // What the page may call on the shell and the workspace does nothing.
  // Founder's dock is offered as the shell offers it on the page's section
  // (Shell.tsx), so the page shows what it will once open.
  const docked = FOUNDER && activeSection(at.pathname) !== "ask",
    dockOpen = shell.assistant.open;
  const quietShell = useMemo(
    () => ({
      openPalette: noop,
      togglePanel: noop,
      assistant: {
        available: docked,
        open: docked && dockOpen,
        toggle: noop,
        compose: noop,
      },
    }),
    [docked, dockOpen],
  );
  const quietWorkspace = useMemo(
    () => ({ ...workspace, notify: noop }),
    [workspace],
  );
  return (
    <div className="hf-preview-frame" aria-hidden inert data-replay-block>
      <div
        className="hf-app hf-preview-page"
        style={{ transform: `scale(${CARD_WIDTH / PAGE_WIDTH})` }}
      >
        <PreviewContext.Provider value>
          <ShellContext.Provider value={quietShell}>
            <PanelSlotContext.Provider value={null}>
              <PageVisitContext.Provider value={noop}>
                <WorkspaceContext.Provider value={quietWorkspace}>
                  <UNSAFE_NavigationContext.Provider value={navigation}>
                    <UNSAFE_LocationContext.Provider value={location}>
                      <ChromeBoundary
                        name="Page preview"
                        fallback={
                          <p className="hf-preview-note">
                            This page can’t be previewed.
                          </p>
                        }
                      >
                        <Suspense
                          fallback={
                            <div className="hf-page hf-page--default">
                              <SkeletonText lines={5} />
                            </div>
                          }
                        >
                          <WorkspaceRoutes
                            onboarding={workspace.onboarding}
                            grantee={workspace.grantee}
                            workflows={workspace.workflows}
                          />
                        </Suspense>
                      </ChromeBoundary>
                    </UNSAFE_LocationContext.Provider>
                  </UNSAFE_NavigationContext.Provider>
                </WorkspaceContext.Provider>
              </PageVisitContext.Provider>
            </PanelSlotContext.Provider>
          </ShellContext.Provider>
        </PreviewContext.Provider>
      </div>
    </div>
  );
}

/**
 * The card for `item`, beside `anchor` (its sidebar link), in the top layer
 * at the end of <body>, so nothing clips it and the page's own elements stay
 * first by id. The pointer on it keeps it open (`onHold`) until it leaves
 * (`onLeave`); a click opens the section (`onOpen` runs first).
 */
export default function PagePreview({
  item,
  anchor,
  onHold,
  onLeave,
  onOpen,
}: {
  item: NavItem;
  anchor: HTMLElement;
  onHold: () => void;
  onLeave: () => void;
  onOpen: () => void;
}) {
  const card = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const el = card.current!;
    try {
      el.showPopover?.();
    } catch {
      /* already shown, or no Popover API: position: fixed still applies */
    }
    const place = () => {
      const head = el.querySelector<HTMLElement>(".hf-preview-head"),
        { top, bottom, right } = anchor.getBoundingClientRect(),
        edge = anchor.closest("aside")?.getBoundingClientRect().right ?? right,
        shellTop =
          parseFloat(
            getComputedStyle(document.documentElement).getPropertyValue(
              "--hf-shell-top",
            ),
          ) || 0;
      const at = placeBeside({
        anchor: { top, bottom },
        edge,
        head: head ? head.offsetTop + head.offsetHeight / 2 : 0,
        card: { width: el.offsetWidth, height: el.offsetHeight },
        viewport: { width: window.innerWidth, height: window.innerHeight },
        shellTop,
      });
      el.style.left = `${at.left}px`;
      el.style.top = `${at.top}px`;
    };
    place();
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
  }, [anchor]);
  useLayoutEffect(
    () => () => {
      try {
        card.current?.hidePopover?.();
      } catch {
        /* already hidden */
      }
    },
    [],
  );
  return createPortal(
    <div
      ref={card}
      popover="manual"
      className="hf-preview"
      data-testid="page-preview"
      onPointerEnter={onHold}
      onPointerLeave={onLeave}
    >
      <div className="hf-preview-head">
        <item.icon size={15} aria-hidden />
        <span className="hf-preview-name">{item.label}</span>
        <span className="hf-preview-hint">{item.hint}</span>
      </div>
      <Miniature key={item.to} to={item.to} />
      <Link
        to={item.to}
        className="hf-preview-link"
        aria-label={`Open ${item.label}`}
        tabIndex={-1}
        onClick={onOpen}
      />
    </div>,
    document.body,
  );
}
