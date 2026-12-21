import {
  Suspense,
  lazy,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import { Link, useLocation, useNavigationType } from "react-router-dom";
import { Bot, ChevronLeft, Menu, Search } from "lucide-react";
import { FOUNDER } from "../../shared/deployment";
import { trackEvent } from "../analytics";
import {
  Dialog,
  PageVisitContext,
  SkeletonText,
  Splitter,
  cx,
  useMedia,
  useStoredState,
} from "../kit";
import { useWorkspace, type ShellUser, type ShellWorkspace } from "../ui";
import { CommandPalette } from "./CommandPalette";
import { ChromeBoundary } from "./ErrorBoundary";
import {
  PanelSlotContext,
  ShellContext,
  type AssistantFrom,
  type DockSeed,
  type PanelSlot,
} from "./context";
import {
  ShellBanner,
  activeSection,
  allSections,
  linkedSections,
  sectionPanels,
} from "./nav";
import { recordRecent } from "./recents";
import {
  EMPTY_TRAIL,
  backFrom,
  navigateTrail,
  type TrailState,
} from "./section-trail";
import { Sidebar, SidebarCards } from "./Sidebar";
import {
  SIDEBAR_MOTION_MS,
  sidebarMotion,
  type SidebarForm,
  type SidebarMotion,
} from "./sidebar-motion";
import {
  DOCK_WIDTH,
  DOCK_WIDTH_KEY,
  DOCK_WIDTH_MAX,
  DOCK_WIDTH_MIN,
  RAIL_WIDTH,
  SIDEBAR_WIDTH_DEFAULT,
  SIDEBAR_WIDTH_KEY,
  SIDEBAR_WIDTH_MAX,
  SIDEBAR_WIDTH_MIN,
  dockDrawerBelow,
  storedDockWidth,
  storedSidebarWidth,
  widestBesideDock,
} from "./sidebar-width";
import type { SectionId, SectionPanel } from "./types";
import { AreaScope, useAreaLevels } from "../areas/workspace/roles-access";
import {
  areaOfPath,
  areaOfSection,
  type AreaKey,
} from "../areas/workspace/roles-model";

// Founder (areas/agent): in this build (next.config.ts), its dock
// loaded once opened.
const AgentDock = lazy(() =>
  import("../areas/agent/dock").then((m) => ({ default: m.AgentDock })),
);
// Whether the dock is open on a wide screen, per browser ("open" or "").
const DOCK_KEY = "foundry.agent.dock";

// What Founder's dock shows while it loads, or if it fails.
const dockLoading = (
  <div className="hf-section-panel-note" aria-busy="true">
    <SkeletonText lines={4} />
  </div>
);
const dockFailed = (
  <p className="hf-section-panel-note">
    Founder hit a problem. Reload to try again.
  </p>
);

// Says where a navigation landed. When the old page took focus with it, focus
// moves to the new page's heading so keyboard users continue from there.
function RouteAnnouncer() {
  const { pathname } = useLocation(),
    [text, setText] = useState(""),
    first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    // Lazy pages render a moment later.
    const timer = setTimeout(() => {
      const heading = document.querySelector<HTMLElement>("#main h1");
      setText(
        heading?.textContent?.trim() ||
          document.title.replace(/ · Helix Foundry$/, ""),
      );
      const active = document.activeElement;
      if (heading && (!active || active === document.body)) {
        if (!heading.hasAttribute("tabindex"))
          heading.setAttribute("tabindex", "-1");
        heading.focus({ preventScroll: true });
      }
    }, 250);
    return () => clearTimeout(timer);
  }, [pathname]);
  return (
    <div className="hf-sr-only" aria-live="polite" aria-atomic="true">
      {text}
    </div>
  );
}

// If the sidebar itself fails, plain links keep the app navigable.
function SidebarFallback() {
  return (
    <nav aria-label="Main navigation" className="hf-sidebar-fallback">
      {linkedSections.map((n) => (
        <Link key={n.id} to={n.to}>
          {n.label}
        </Link>
      ))}
    </nav>
  );
}

// A section's panel as its own sidebar, a landmark that scrolls on its own
// under its head (Back, to where the reader was before the section, its
// title and its actions), with the jobs and the review nudge at its foot as
// the labelled sidebar has them; if it fails, the rail keeps the app
// navigable. A page panel holds the slot the page portals into, and shows its
// fallback while no page has claimed it, named as the page's content is once
// one has. Beside the rail on a desk it slides out from behind it as it
// enters, and back under it as it leaves, out of reach while it does (a
// page panel's content left with its page).
function PanelAside({
  panel,
  area,
  back,
  motion,
  onNavigate,
  slotRef,
  claimed,
  id,
  children,
}: {
  panel: SectionPanel;
  // The panel's section's area (Settings › Roles), never the open page's:
  // Settings' panel is Settings' on its Usage page too.
  area: AreaKey;
  back: { to: string; label: string };
  motion?: "entering" | "leaving";
  onNavigate?: () => void;
  slotRef: (element: HTMLElement | null) => void;
  claimed: string | null;
  id?: string;
  // The width handle, beside the page.
  children?: ReactNode;
}) {
  const page = panel.kind === "page",
    leaving = motion === "leaving",
    Own = page ? panel.fallback : panel.component,
    Actions = panel.actions;
  return (
    <aside
      id={id}
      className={cx("hf-section-panel", motion && `is-${motion}`)}
      aria-label={(page && claimed) || panel.label}
      aria-hidden={leaving || undefined}
      inert={leaving}
    >
      <div className="hf-side-head">
        <Link
          to={back.to}
          className="hf-btn hf-btn--ghost hf-btn--sm hf-btn--icon hf-side-back"
          aria-label={back.label}
          title={back.label}
          onClick={onNavigate}
        >
          <ChevronLeft size={17} aria-hidden />
        </Link>
        <h2 className="hf-side-title">{panel.title}</h2>
        {Actions && (
          <ChromeBoundary name={`${panel.title} actions`} fallback={null}>
            <Suspense fallback={null}>
              <AreaScope area={area} panel>
                <Actions onNavigate={onNavigate} />
              </AreaScope>
            </Suspense>
          </ChromeBoundary>
        )}
      </div>
      <div className="hf-side-body">
        {page && !leaving && <div ref={slotRef} className="hf-panel-slot" />}
        {!(page && (claimed || leaving)) && (
          <ChromeBoundary
            name={panel.label}
            fallback={
              <p className="hf-section-panel-note">
                This panel hit a problem. Reload to try again.
              </p>
            }
          >
            <Suspense
              fallback={
                <div className="hf-section-panel-note" aria-busy="true">
                  <SkeletonText lines={4} />
                </div>
              }
            >
              <AreaScope area={area} panel>
                <Own onNavigate={onNavigate} />
              </AreaScope>
            </Suspense>
          </ChromeBoundary>
        )}
      </div>
      <div className="hf-side-foot">
        <SidebarCards />
      </div>
      {children}
    </aside>
  );
}

// Workspace chrome: an area's banner across the top when it shows one, the
// sidebar on every page, mobile bar and drawer, the command palette, and
// Founder's dock (⌘J, the sidebar's button or the palette): a column right
// of the page on a wide screen, kept open per browser, else a drawer (where
// the page would keep less than its least width beside it: sidebar-width.ts).
// The sidebar is the labelled one, or, while the open section has a panel,
// the rail of section icons with the panel beside it as the section's own
// sidebar, whose Back returns to where the reader was before the section
// (section-trail.ts). Either is as wide as this browser chose, by its right
// edge's handle. Going between them moves on a desk (sidebar-motion.ts):
// never on the first page, nor for a reader who asks for less motion.
// Closing the column gives the focus back to what opened it.
// A grantee's Founder only reads and asks about what its grants cover.
// Founder's own page (/ask, and /, which opens it) has no dock, nor a way to
// open one: the page is Founder. While the workspace is onboarding, the
// sidebar holds only the workspace and the account, and there is no palette;
// a grantee has no palette either (what it lists, a grantee can't read).
export function Shell({
  workspaces,
  current,
  user,
  onSwitch,
  children,
}: {
  workspaces: ShellWorkspace[];
  current: ShellWorkspace;
  user: ShellUser;
  onSwitch: (id: string) => void;
  children: ReactNode;
}) {
  const { notify, onboarding, grantee } = useWorkspace(),
    searchable = !onboarding && !grantee;
  const [palette, setPalette] = useState<{ query: string } | null>(null),
    [drawer, setDrawer] = useState(false);
  const { pathname, search } = useLocation(),
    here = pathname + search;
  // The open section's panel, if it has one and it shows on this path. It
  // is the section's sidebar, beside the rail; the Explorer's [
  // (useShell().togglePanel) hides and shows it for the visit, so another
  // section, or a reload, has it back.
  const section = activeSection(pathname),
    // While onboarding only Settings keeps its panel: the account menu's
    // Settings is the way in, and its pages (AI models, the plan) are
    // reached from the panel.
    given =
      onboarding && section !== "settings"
        ? undefined
        : section && sectionPanels[section],
    levels = useAreaLevels(),
    // None where the user's role has the page's area Hidden (Settings ›
    // Roles): the page says so.
    panel =
      given &&
      (!given.shows || given.shows(pathname)) &&
      levels(areaOfPath(pathname)) !== "hidden"
        ? given
        : undefined;
  const [hiddenIn, setHiddenIn] = useState<SectionId | null>(null),
    panelOpen = !section || hiddenIn !== section;
  if (hiddenIn && hiddenIn !== section) setHiddenIn(null);
  // The sections entered and where from, for Back; a workspace starts
  // afresh. A replaced page (a redirect, a callback) is no Back target.
  const navigation = useNavigationType(),
    [trailState, setTrailState] = useState<TrailState>(EMPTY_TRAIL),
    trail = trailState.trail;
  useEffect(() => {
    setTrailState((t) =>
      navigateTrail(
        t,
        { section: section ?? null, at: here },
        navigation === "REPLACE",
      ),
    );
  }, [here, section]);
  useEffect(() => {
    setTrailState((t) => ({ ...t, trail: [], before: [] }));
  }, [current.id]);
  const backTo = backFrom(trail, section ?? null),
    backSection = allSections.find(
      (n) => n.id === activeSection(backTo.split(/[?#]/)[0]!),
    ),
    back = {
      to: backTo,
      label: backSection ? `Back to ${backSection.label}` : "Back",
    };
  // A phone shows the panel in the drawer only.
  const narrow = useMedia("(max-width: 800px)"),
    rail = !!panel && !narrow;
  // How the sidebar moves when its form changes (sidebar-motion.ts), worked
  // out as the change renders so the move starts with it, and kept for the
  // move's length: the section's sidebar that leaves stays until it has.
  // Crossing a phone's width, or a reader who asks for less motion, has none.
  const form: SidebarForm = {
      rail,
      beside: rail && panelOpen ? (section ?? null) : null,
    },
    still = useMedia("(prefers-reduced-motion: reduce)"),
    [was, setWas] = useState({ ...form, narrow }),
    [motion, setMotion] = useState<SidebarMotion | null>(null),
    // Where the reader arrived, while every page since replaced the one
    // before it (a redirect, a callback): null once they went anywhere.
    [arrival, setArrival] = useState<string | null>(here);
  // A change a replace makes (the arrival's redirect among them) has no
  // motion: the page it leaves was never the reader's.
  const quiet =
    navigation === "REPLACE" || (arrival !== null && here === arrival);
  if (arrival !== null && here !== arrival)
    setArrival(navigation === "REPLACE" ? here : null);
  if (
    was.rail !== form.rail ||
    was.beside !== form.beside ||
    was.narrow !== narrow
  ) {
    setWas({ ...form, narrow });
    setMotion(
      still || narrow || was.narrow || quiet ? null : sidebarMotion(was, form),
    );
  }
  // The move ends when the sidebar's width, the section's sidebar and the
  // names fading in with them have finished (read once the styles that start
  // them apply; a skeleton's endless shimmer doesn't count), or, if
  // something keeps them from running, a while after it should have.
  const shellRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const el = shellRef.current;
    if (!motion || !el) return;
    let over = false;
    const end = () => {
      if (over) return;
      over = true;
      setMotion((m) => (m === motion ? null : m));
    };
    void getComputedStyle(el).width;
    const moving = [
      ...el.querySelectorAll<HTMLElement>(
        ":scope > :is(.hf-sidebar, .hf-section-panel)",
      ),
    ]
      .flatMap((side) => side.getAnimations?.({ subtree: true }) ?? [])
      .filter((a) => a.effect?.getComputedTiming().endTime !== Infinity);
    void Promise.allSettled(moving.map((a) => a.finished)).then(end);
    const timer = setTimeout(end, SIDEBAR_MOTION_MS * 5);
    return () => {
      over = true;
      clearTimeout(timer);
    };
  }, [motion]);
  const leaving = !form.beside ? (motion?.leaving ?? null) : null,
    besidePanel = form.beside ? panel : leaving && sectionPanels[leaving];
  // The sidebar's width and the dock column's, each as this browser chose
  // by dragging or keying its edge. A drag writes its CSS variable on the
  // shell each frame and keeps the width once let go, so nothing re-renders
  // as it moves and whether the dock is a column hangs on kept widths only.
  const [widthStored, setWidthStored] = useStoredState(SIDEBAR_WIDTH_KEY, ""),
    width = storedSidebarWidth(widthStored),
    [dockWidthStored, setDockWidthStored] = useStoredState(DOCK_WIDTH_KEY, ""),
    dockWidth = storedDockWidth(dockWidthStored),
    left = rail ? RAIL_WIDTH + (panelOpen ? width : 0) : width,
    sidebarId = useId(),
    dockId = useId(),
    setShellVar = (name: string, px: number) =>
      shellRef.current?.style.setProperty(name, `${px}px`);
  const assistant =
      FOUNDER && section !== "ask" && levels("founder") !== "hidden",
    dockDrawer = useMedia(`(max-width: ${dockDrawerBelow(left, dockWidth)}px)`),
    [dockStored, setDockStored] = useStoredState(DOCK_KEY, ""),
    [dockDrawerOpen, setDockDrawerOpen] = useState(false),
    dockOpen =
      assistant && (dockDrawer ? dockDrawerOpen : dockStored === "open"),
    dockColumn = dockOpen && !dockDrawer;
  // The dock's width lives on the root, not the shell: toasts and the star
  // prompt, outside the shell (in <body> or the top dialog), sit left of the
  // column by it. Set before paint, and gone with the column.
  useLayoutEffect(() => {
    if (!dockColumn) return;
    const root = document.documentElement.style;
    root.setProperty("--hf-dock-width", `${dockWidth}px`);
    return () => {
      root.removeProperty("--hf-dock-width");
    };
  }, [dockColumn, dockWidth]);
  // While the dock is a column, the sidebar widens only as far as leaves it
  // its room: its edge stops there rather than turn the dock into a drawer.
  const handle = (
    <Splitter
      side="right"
      label="Resize sidebar"
      value={width}
      min={SIDEBAR_WIDTH_MIN}
      max={() =>
        dockColumn
          ? widestBesideDock(
              window.innerWidth,
              (rail ? RAIL_WIDTH : 0) + dockWidth,
              SIDEBAR_WIDTH_MIN,
              SIDEBAR_WIDTH_MAX,
            )
          : SIDEBAR_WIDTH_MAX
      }
      defaultValue={SIDEBAR_WIDTH_DEFAULT}
      controls={sidebarId}
      valueText={(w) => `Sidebar ${w} pixels`}
      onPreview={(w) => setShellVar("--hf-sidebar-width", w)}
      onCommit={(w) =>
        setWidthStored(w === SIDEBAR_WIDTH_DEFAULT ? "" : String(w))
      }
    />
  );
  // What had the focus when the dock opened, which has it back when the
  // column closes (the drawer, a dialog, gives it back itself).
  const dockOpener = useRef<HTMLElement | null>(null),
    dockWasOpen = useRef(dockOpen);
  useEffect(() => {
    const closed = dockWasOpen.current && !dockOpen;
    dockWasOpen.current = dockOpen;
    if (!closed || dockDrawer) return;
    const focused = document.activeElement;
    if (focused && focused !== document.body) return;
    const back = dockOpener.current?.isConnected
      ? dockOpener.current
      : document.getElementById("main");
    back?.focus();
  }, [dockOpen, dockDrawer]);
  useEffect(() => {
    setDrawer(false);
    setPalette(null);
    setDockDrawerOpen(false);
  }, [pathname, current.id]);
  const closeDock = useCallback(
    () => (dockDrawer ? setDockDrawerOpen(false) : setDockStored("")),
    [dockDrawer, setDockStored],
  );
  // What a compose asked the dock's new thread to start with, until the
  // dock is next opened or closed another way.
  const [dockSeed, setDockSeed] = useState<DockSeed | null>(null);
  // Whether the reader opened the dock showing, which then takes the focus;
  // one kept open (a page that loads with it, or one gone to from Founder's
  // page) leaves it where the reader put it.
  const [dockAsked, setDockAsked] = useState(false);
  // Used once: a dock that mounts again (back from Founder's page, or
  // between column and drawer) keeps its thread and starts empty.
  useEffect(() => {
    if (dockOpen) return;
    setDockSeed(null);
    setDockAsked(false);
  }, [dockOpen]);
  const opening = useCallback(
    (from: AssistantFrom) => {
      if (dockOpen) return;
      setDockAsked(true);
      trackEvent("agent_dock_opened", { from });
      dockOpener.current =
        document.activeElement instanceof HTMLElement
          ? document.activeElement
          : null;
    },
    [dockOpen],
  );
  const toggleDock = useCallback(
    (from: AssistantFrom) => {
      opening(from);
      setDockSeed(null);
      if (dockDrawer) setDockDrawerOpen((o) => !o);
      else setDockStored((s) => (s === "open" ? "" : "open"));
    },
    [opening, dockDrawer, setDockStored],
  );
  const composeDock = useCallback(
    (text: string, from: AssistantFrom) => {
      opening(from);
      setDockSeed((s) => ({ text, n: (s?.n ?? 0) + 1 }));
      if (dockDrawer) setDockDrawerOpen(true);
      else setDockStored("open");
    },
    [opening, dockDrawer, setDockStored],
  );
  useEffect(() => {
    if (!assistant) return;
    const key = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "j") {
        e.preventDefault();
        toggleDock("shortcut");
      }
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [assistant, toggleDock]);
  // A page panel's slot, beside the sidebar or in the drawer (the drawer's
  // while it is open), and the label of the content a page put there.
  const [pageSlot, setPageSlot] = useState<HTMLElement | null>(null),
    [drawerSlot, setDrawerSlot] = useState<HTMLElement | null>(null),
    [claimed, setClaimed] = useState<string | null>(null);
  const claim = useCallback((label: string) => {
    setClaimed(label);
    return () => setClaimed((c) => (c === label ? null : c));
  }, []);
  const closeDrawer = useCallback(() => setDrawer(false), []);
  const slot = useMemo<PanelSlot | null>(() => {
    if (panel?.kind !== "page") return null;
    if (drawerSlot)
      return { element: drawerSlot, onNavigate: closeDrawer, claim };
    return pageSlot && { element: pageSlot, claim };
  }, [panel?.kind, drawerSlot, pageSlot, closeDrawer, claim]);
  useEffect(() => {
    if (!searchable) return;
    const key = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setPalette((p) => (p ? null : { query: "" }));
      }
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [searchable]);
  const shell = useMemo(
    () => ({
      openPalette: (query = "") => {
        setDrawer(false);
        setPalette({ query });
      },
      togglePanel: () =>
        narrow
          ? setDrawer((d) => !d)
          : setHiddenIn((h) => (h === section ? null : (section ?? null))),
      assistant: {
        available: assistant,
        open: dockOpen,
        toggle: toggleDock,
        compose: composeDock,
      },
    }),
    [narrow, section, assistant, dockOpen, toggleDock, composeDock],
  );
  const visit = useCallback(
    (title: string) =>
      recordRecent(
        current.id,
        window.location.pathname + window.location.search,
        title,
      ),
    [current.id],
  );
  const closePalette = useCallback(() => setPalette(null), []);
  const sidebarProps = { workspaces, current, user, onSwitch };
  return (
    <ShellContext.Provider value={shell}>
      <PanelSlotContext.Provider value={slot}>
        <PageVisitContext.Provider value={visit}>
          <a className="hf-skip" href="#main">
            Skip to content
          </a>
          {ShellBanner && (
            <ChromeBoundary name="Banner">
              <Suspense fallback={null}>
                <ShellBanner />
              </Suspense>
            </ChromeBoundary>
          )}
          <div
            ref={shellRef}
            className={cx("hf-shell", motion?.resize && "is-resizing")}
            style={
              {
                "--hf-sidebar-width": `${width}px`,
              } as CSSProperties
            }
          >
            <aside
              id={rail ? undefined : sidebarId}
              className={cx("hf-sidebar", rail && "is-rail")}
            >
              <ChromeBoundary name="Sidebar" fallback={<SidebarFallback />}>
                <Sidebar {...sidebarProps} rail={rail} />
              </ChromeBoundary>
              {!rail && handle}
            </aside>
            {besidePanel && (
              <PanelAside
                key={form.beside ?? leaving}
                panel={besidePanel}
                area={areaOfSection((form.beside ?? leaving)!)}
                back={back}
                motion={
                  !form.beside
                    ? "leaving"
                    : motion?.entering === form.beside
                      ? "entering"
                      : undefined
                }
                slotRef={setPageSlot}
                claimed={claimed}
                id={form.beside ? sidebarId : undefined}
              >
                {form.beside && handle}
              </PanelAside>
            )}
            {rail && !besidePanel && (
              // The section's sidebar is hidden ([): its cards (jobs
              // followed, cards to decide) wait beside the rail instead.
              <div className="hf-rail-cards">
                <SidebarCards />
              </div>
            )}
            <div className="hf-main-col">
              <header className="hf-mobile-bar">
                <button
                  type="button"
                  className="hf-btn hf-btn--ghost hf-btn--md hf-btn--icon"
                  aria-label="Open navigation"
                  onClick={() => setDrawer(true)}
                >
                  <Menu size={18} aria-hidden />
                </button>
                <Link
                  to="/"
                  className="hf-brand"
                  aria-label="Helix Foundry home"
                >
                  <span className="hf-brand-name">
                    helix<span>foundry</span>
                  </span>
                </Link>
                <span className="hf-mobile-ws">{current.name}</span>
                {searchable && (
                  <button
                    type="button"
                    className="hf-btn hf-btn--ghost hf-btn--md hf-btn--icon"
                    aria-label="Search"
                    onClick={() => shell.openPalette()}
                  >
                    <Search size={17} aria-hidden />
                  </button>
                )}
                {assistant && (
                  <button
                    type="button"
                    className="hf-btn hf-btn--ghost hf-btn--md hf-btn--icon"
                    aria-label="Founder side chat"
                    aria-pressed={dockOpen}
                    onClick={() => toggleDock("button")}
                  >
                    <Bot size={17} aria-hidden />
                  </button>
                )}
              </header>
              <main className="hf-main" id="main" tabIndex={-1}>
                {children}
              </main>
            </div>
            {dockColumn && (
              <aside id={dockId} className="hf-assistant" aria-label="Founder">
                <Splitter
                  side="left"
                  reverse
                  label="Resize Founder"
                  value={dockWidth}
                  min={DOCK_WIDTH_MIN}
                  max={() =>
                    widestBesideDock(
                      window.innerWidth,
                      left,
                      DOCK_WIDTH_MIN,
                      DOCK_WIDTH_MAX,
                    )
                  }
                  defaultValue={DOCK_WIDTH}
                  controls={dockId}
                  valueText={(w) => `Founder ${w} pixels`}
                  onPreview={(w) =>
                    document.documentElement.style.setProperty(
                      "--hf-dock-width",
                      `${w}px`,
                    )
                  }
                  onCommit={(w) =>
                    setDockWidthStored(w === DOCK_WIDTH ? "" : String(w))
                  }
                />
                <ChromeBoundary name="Founder" fallback={dockFailed}>
                  <Suspense fallback={dockLoading}>
                    <AgentDock
                      onClose={closeDock}
                      seed={dockSeed}
                      opened={dockAsked ? "asked" : "kept"}
                    />
                  </Suspense>
                </ChromeBoundary>
              </aside>
            )}
            {dockOpen && dockDrawer && (
              <Dialog
                title="Founder"
                hideTitle
                variant="drawer"
                className="hf-assistant-drawer"
                onClose={closeDock}
              >
                <ChromeBoundary name="Founder" fallback={dockFailed}>
                  <Suspense fallback={dockLoading}>
                    <AgentDock
                      onClose={closeDock}
                      onNavigate={closeDock}
                      seed={dockSeed}
                      opened={dockAsked ? "asked" : "kept"}
                    />
                  </Suspense>
                </ChromeBoundary>
              </Dialog>
            )}
            <RouteAnnouncer />
            {palette && (
              <ChromeBoundary
                name="Command palette"
                onError={() => {
                  closePalette();
                  notify("Search hit a problem. Try again.", true);
                }}
              >
                <CommandPalette
                  initialQuery={palette.query}
                  workspaces={workspaces}
                  current={current}
                  onSwitch={onSwitch}
                  onClose={closePalette}
                />
              </ChromeBoundary>
            )}
            {drawer && (
              <Dialog
                title="Navigation"
                hideTitle
                variant="drawer"
                side="left"
                className={cx("hf-nav-drawer", panel && "has-panel")}
                onClose={closeDrawer}
              >
                <ChromeBoundary
                  name="Navigation"
                  fallback={<SidebarFallback />}
                >
                  {panel ? (
                    <div className="hf-drawer-rail">
                      <Sidebar {...sidebarProps} rail onClose={closeDrawer} />
                      <PanelAside
                        key={section}
                        panel={panel}
                        area={areaOfSection(section!)}
                        back={back}
                        onNavigate={closeDrawer}
                        slotRef={setDrawerSlot}
                        claimed={claimed}
                      />
                    </div>
                  ) : (
                    <Sidebar {...sidebarProps} onClose={closeDrawer} />
                  )}
                </ChromeBoundary>
              </Dialog>
            )}
          </div>
        </PageVisitContext.Provider>
      </PanelSlotContext.Provider>
    </ShellContext.Provider>
  );
}
