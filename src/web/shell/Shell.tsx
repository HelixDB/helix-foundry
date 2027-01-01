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
  useDelayedFlag,
  useMedia,
  useStoredState,
} from "../kit";
import { useWorkspace, type ShellUser, type ShellWorkspace } from "../ui";
import { usePlanEnded } from "../areas/workspace/plan-ended";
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
import { focusVisit } from "../kit/focus";
import {
  SPOTS_KEY,
  arrival,
  keepSpot,
  readSpots,
  type Followed,
  type Spot,
} from "./route-memory";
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
import { useRoutePending } from "./route-pending";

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

// Scrolls to `target` once the page is tall enough to hold it (a Back's rows
// may arrive a few frames later), else after about 3 s as far as it goes;
// never once the reader scrolls themselves. `then` gets where it landed.
// Returns what stops it.
function scrollWhenRoom(target: number, then: (y: number) => void) {
  let frame = 0;
  const stop = () => {
    cancelAnimationFrame(frame);
    window.removeEventListener("wheel", stop);
    window.removeEventListener("touchstart", stop);
  };
  const place = (n: number) => {
    const room = document.documentElement.scrollHeight - window.innerHeight;
    if (room >= target || n >= 180) {
      stop();
      window.scrollTo(0, Math.min(target, Math.max(room, 0)));
      then(window.scrollY);
    } else frame = requestAnimationFrame(() => place(n + 1));
  };
  window.addEventListener("wheel", stop, { passive: true });
  window.addEventListener("touchstart", stop, { passive: true });
  place(0);
  return stop;
}

// A reload, or a return across documents (from Stripe or WorkOS), puts its
// entry where it was left, once per document: the history's scroll
// restoration is the shell's (manual), so the browser doesn't.
let restoredOnLoad = false;

// What a URL change does to scroll and focus (route-memory.ts): a new page
// starts at the top (or its #hash) and focus lands on its heading, for the
// visit, its title said politely 100 ms later; Back and Forward put the page
// where it was left, focus on the control that was followed; a change of the
// query alone (a tab, a filter), or a redirect straight back to the page
// left (a section's link on its own page), moves neither. Focus moves only
// from where the navigation left it (<body>, the old page, the sidebar, a
// menu, the palette): never out of Founder's dock, a section sidebar's tree,
// a dialog the new page opened or what the new page focused itself, and
// never once the reader has pressed a key or the pointer, or moved the focus
// themselves, while the page was on its way.
function RouteFocus() {
  const location = useLocation(),
    type = useNavigationType(),
    [text, setText] = useState(""),
    prev = useRef(location),
    // Where a new page's navigation started while it hasn't landed: a
    // redirect back to it is no new page.
    leaving = useRef<string | null>(null),
    // The current entry's scroll offset, as last scrolled: by the time a new
    // page renders, the document may have clamped it.
    y = useRef(0),
    // The control the current page was last pressed on, to find on Back.
    followed = useRef<Followed | undefined>(undefined);
  const save = useCallback((key: string) => {
    try {
      const spots = readSpots(sessionStorage.getItem(SPOTS_KEY));
      sessionStorage.setItem(
        SPOTS_KEY,
        JSON.stringify(
          keepSpot(spots, key, {
            y: y.current,
            ...(followed.current && { followed: followed.current }),
          }),
        ),
      );
    } catch {
      // Storage blocked: Back starts at the top.
    }
  }, []);
  useEffect(() => {
    const manual = "scrollRestoration" in history;
    if (manual) history.scrollRestoration = "manual";
    const scrolled = () => (y.current = window.scrollY);
    const press = (e: Event) => {
      if (e instanceof KeyboardEvent && e.key !== "Enter" && e.key !== " ")
        return;
      const el = e.target instanceof Element ? e.target : null;
      if (!el?.closest("#main, .hf-section-panel")) return;
      const keyed = el.closest<HTMLElement>("[data-focus-key]"),
        link = el.closest("a[href]"),
        id = el.closest("[id]")?.id;
      followed.current = keyed?.dataset.focusKey
        ? { by: "key", value: keyed.dataset.focusKey }
        : link
          ? { by: "href", value: link.getAttribute("href")! }
          : id && id !== "main"
            ? { by: "id", value: id }
            : undefined;
    };
    const left = () => save(prev.current.key);
    window.addEventListener("scroll", scrolled, { passive: true });
    document.addEventListener("pointerdown", press, true);
    document.addEventListener("keydown", press, true);
    window.addEventListener("pagehide", left);
    let stopRestore: (() => void) | undefined;
    const loaded = performance.getEntriesByType?.("navigation")[0] as
      | PerformanceNavigationTiming
      | undefined;
    if (
      !restoredOnLoad &&
      (loaded?.type === "reload" || loaded?.type === "back_forward")
    ) {
      let spot: Spot | undefined;
      try {
        spot = readSpots(sessionStorage.getItem(SPOTS_KEY))[prev.current.key];
      } catch {
        // Storage blocked: it starts at the top.
      }
      if (spot?.y)
        stopRestore = scrollWhenRoom(spot.y, (at) => (y.current = at));
    }
    restoredOnLoad = true;
    return () => {
      stopRestore?.();
      if (manual) history.scrollRestoration = "auto";
      window.removeEventListener("scroll", scrolled);
      document.removeEventListener("pointerdown", press, true);
      document.removeEventListener("keydown", press, true);
      window.removeEventListener("pagehide", left);
    };
  }, [save]);
  useLayoutEffect(() => {
    const from = prev.current;
    if (from.key === location.key) return;
    prev.current = location;
    save(from.key);
    followed.current = undefined;
    if (type === "REPLACE" && leaving.current === location.pathname) {
      leaving.current = null;
      return;
    }
    let spots: Record<string, Spot> = {};
    try {
      spots = readSpots(sessionStorage.getItem(SPOTS_KEY));
    } catch {
      // Storage blocked: nothing to restore.
    }
    const next = arrival(from, location, type, spots);
    if (next.kind === "same") return;
    leaving.current = next.kind === "new" ? from.pathname : null;
    const before = document.activeElement,
      start = performance.now(),
      wanted = next.kind === "back" ? next.spot?.followed : undefined;
    let frame = 0,
      timer: ReturnType<typeof setTimeout> | undefined,
      done = false,
      // The reader pressed a key or the pointer, or scrolled, while the
      // page was on its way: focus and the #hash are theirs from then.
      acted = false,
      // What had the focus once the navigation's own moves were done.
      settled: Element | null = null,
      stopRestore: (() => void) | undefined;
    // Where the page starts: the top, its #hash, or, on Back, where it was
    // left.
    if (next.kind === "new") {
      window.scrollTo(0, 0);
      y.current = 0;
    } else
      stopRestore = scrollWhenRoom(next.spot?.y ?? 0, (at) => (y.current = at));
    const act = () => (acted = true);
    const main = document.getElementById("main");
    const find = () => {
      if (next.kind === "new" && next.hash && !acted)
        document.getElementById(next.hash)?.scrollIntoView();
      const heading = [
          ...(main?.querySelectorAll<HTMLElement>("h1") ?? []),
        ].find((h) => h.textContent?.trim()),
        by = (f: Followed) =>
          f.by === "id"
            ? document.getElementById(f.value)
            : document.querySelector<HTMLElement>(
                `:is(#main, .hf-section-panel) ${
                  f.by === "key"
                    ? `[data-focus-key="${CSS.escape(f.value)}"]`
                    : `a[href="${CSS.escape(f.value)}"]`
                }`,
              ),
        back = wanted && by(wanted),
        waited = performance.now() - start;
      // On Back, the control followed, if it shows within a moment; else
      // the heading; else, after a while, the page itself.
      return back?.getClientRects().length
        ? back
        : (!wanted || waited > 600) && heading
          ? heading
          : waited > 3000
            ? main
            : null;
    };
    const land = () => {
      const target = find();
      if (!target) return false;
      done = true;
      leaving.current = null;
      observer.disconnect();
      clearTimeout(timer);
      const active = document.activeElement,
        // The new page, or the reader, focused something of its own.
        moved =
          active instanceof HTMLElement &&
          active !== before &&
          active !== document.body &&
          active.isConnected &&
          !!main?.contains(active),
        kept =
          acted ||
          moved ||
          // Focus moved since the first frame, anywhere but to <body> (where
          // an old page's control leaves it as it goes).
          (settled !== null &&
            active !== settled &&
            active !== document.body) ||
          // A tree in a section's sidebar (the documents) is browsed from
          // the keyboard: Enter opens a row's page and the row keeps focus.
          !!active?.closest(
            ".hf-assistant, .hf-assistant-drawer, .hf-section-panel [role=tree]",
          ) ||
          !!document.querySelector(
            "dialog:modal:not(.hf-palette, .hf-nav-drawer)",
          );
      if (!kept) focusVisit(target);
      timer = setTimeout(
        () =>
          setText(
            [...(main?.querySelectorAll("h1") ?? [])]
              .map((h) => h.textContent?.trim())
              .find(Boolean) || document.title.replace(/ · Helix Foundry$/, ""),
          ),
        100,
      );
      return true;
    };
    // After the frame, so a palette or menu that closed with the navigation
    // has put its focus back first; from then, what the reader does is
    // theirs.
    const observer = new MutationObserver(() => land());
    frame = requestAnimationFrame(() => {
      if (land()) return;
      settled = document.activeElement;
      document.addEventListener("keydown", act, true);
      document.addEventListener("pointerdown", act, true);
      window.addEventListener("wheel", act, { passive: true });
      window.addEventListener("touchstart", act, { passive: true });
      if (main)
        observer.observe(main, {
          childList: true,
          subtree: true,
          characterData: true,
        });
      const tick = () => {
        if (!done && !land()) timer = setTimeout(tick, 300);
      };
      timer = setTimeout(tick, 300);
    });
    return () => {
      cancelAnimationFrame(frame);
      clearTimeout(timer);
      stopRestore?.();
      observer.disconnect();
      document.removeEventListener("keydown", act, true);
      document.removeEventListener("pointerdown", act, true);
      window.removeEventListener("wheel", act);
      window.removeEventListener("touchstart", act);
    };
  }, [location, type, save]);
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
  switching = false,
  children,
}: {
  workspaces: ShellWorkspace[];
  current: ShellWorkspace;
  user: ShellUser;
  onSwitch: (id: string) => void;
  // Another workspace was chosen and is being read: this one's page dims.
  switching?: boolean;
  children: ReactNode;
}) {
  const { notify, onboarding, grantee } = useWorkspace(),
    searchable = !onboarding && !grantee;
  // `at` is the path it was opened at.
  const [palette, setPalette] = useState<{ query: string; at: string } | null>(
      null,
    ),
    [drawer, setDrawer] = useState(false);
  const { pathname, search } = useLocation(),
    here = pathname + search;
  // A click into a page whose code or data is still on its way dims the page
  // it leaves at once and, past 300ms, runs a line along the top.
  const routePending = useRoutePending() || switching,
    slowRoute = useDelayedFlag(routePending, 300, 400);
  // The open section's panel, if it has one and it shows on this path. It
  // is the section's sidebar, beside the rail; the Explorer's [
  // (useShell().togglePanel) hides and shows it for the visit, so another
  // section, or a reload, has it back.
  const section = activeSection(pathname),
    ended = usePlanEnded(),
    // While onboarding only Settings keeps its panel: the account menu's
    // Settings is the way in, and its pages (AI models, the plan) are
    // reached from the panel. Once the plan has ended, Connectors too: what
    // the wizard connected is still there.
    given =
      onboarding && section !== "settings" && !(ended && section === "data")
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
  // The column slides in from the right edge and back out (shell.css), so
  // closing keeps it, inert, until it has gone. Reopening mid-slide turns it
  // back from where it is; becoming the drawer drops it at once.
  const column = dockColumn,
    [columnWas, setColumnWas] = useState(column),
    [dockClosing, setDockClosing] = useState(false),
    // Kept open from an earlier visit, it is there from the first frame.
    [dockMoved, setDockMoved] = useState(false);
  if (columnWas !== column) {
    setColumnWas(column);
    setDockClosing(!column && !dockDrawer);
    setDockMoved(true);
  }
  // The dock's width lives on the root, not the shell: toasts and the star
  // prompt, outside the shell (in <body> or the top dialog), sit left of the
  // column by it. Set before paint, and gone once the column has.
  // Kept while the column slides out, so it leaves at the width it had.
  const dockShown = column || dockClosing;
  useLayoutEffect(() => {
    if (!dockShown) return;
    const root = document.documentElement.style;
    root.setProperty("--hf-dock-width", `${dockWidth}px`);
    return () => {
      root.removeProperty("--hf-dock-width");
    };
  }, [dockShown, dockWidth]);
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
    // The column closing is inert as it slides out: focus left in it is lost.
    const focused = document.activeElement;
    if (
      focused &&
      focused !== document.body &&
      !focused.closest(".hf-assistant")
    )
      return;
    const back = dockOpener.current?.isConnected
      ? dockOpener.current
      : document.getElementById("main");
    back?.focus();
  }, [dockOpen, dockDrawer]);
  useEffect(() => {
    setDrawer(false);
    // The URL changes before its page is here, so a palette opened between
    // the two stays.
    setPalette((p) => (p?.at === pathname ? p : null));
    setDockDrawerOpen(false);
  }, [pathname, current.id]);
  const dockSheet = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!dockClosing) return;
    const done = () => setDockClosing(false),
      sheet = dockSheet.current,
      ended = (e: TransitionEvent) => {
        if (e.target === sheet) done();
      };
    sheet?.addEventListener("transitionend", ended);
    const timer = setTimeout(done, 500);
    return () => {
      sheet?.removeEventListener("transitionend", ended);
      clearTimeout(timer);
    };
  }, [dockClosing]);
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
        setPalette((p) =>
          p ? null : { query: "", at: window.location.pathname },
        );
      }
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [searchable]);
  const shell = useMemo(
    () => ({
      openPalette: (query = "") => {
        setDrawer(false);
        setPalette({ query, at: window.location.pathname });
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
          {/* Lands on the page's heading (the main box only when it has
              none), with no #main left in the URL. */}
          <a
            className="hf-skip"
            href="#main"
            onClick={(e) => {
              e.preventDefault();
              const main = document.getElementById("main");
              const target =
                [...(main?.querySelectorAll<HTMLElement>("h1") ?? [])].find(
                  (h) => h.textContent?.trim(),
                ) ?? main;
              if (!target) return;
              focusVisit(target);
              target.scrollIntoView({ block: "nearest" });
            }}
          >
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
              {slowRoute && <div className="hf-route-progress" aria-hidden />}
              <main
                className="hf-main"
                id="main"
                tabIndex={-1}
                aria-busy={routePending || undefined}
                data-pending={routePending || undefined}
                // The workspace left takes no clicks while the next is read.
                inert={switching}
              >
                {children}
              </main>
            </div>
            {(column || dockClosing) && (
              <aside
                id={dockId}
                className={cx(
                  "hf-assistant",
                  dockMoved && "is-sliding",
                  !column && "is-closing",
                )}
                aria-label="Founder"
                inert={!column}
              >
                {column && (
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
                )}
                <div className="hf-assistant-frame">
                  <div ref={dockSheet} className="hf-assistant-sheet">
                    <ChromeBoundary name="Founder" fallback={dockFailed}>
                      <Suspense fallback={dockLoading}>
                        <AgentDock
                          onClose={closeDock}
                          seed={dockSeed}
                          opened={dockAsked ? "asked" : "kept"}
                        />
                      </Suspense>
                    </ChromeBoundary>
                  </div>
                </div>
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
            <RouteFocus />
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
