import {
  Suspense,
  lazy,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type FocusEvent,
  type PointerEvent,
  type ReactNode,
} from "react";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { PanelRight, SquarePen, X } from "lucide-react";
import { FOUNDER } from "../../shared/deployment";
import { useAllowance } from "../areas/workspace/allowance";
import { PlanLine, usePlanEnded } from "../areas/workspace/plan-ended";
import {
  SkeletonText,
  Splitter,
  cx,
  useDialogDismiss,
  useMedia,
  useStoredState,
  Kbd,
  ariaKeys,
  formatKeys,
} from "../kit";
import {
  canManage,
  useWorkspace,
  type ShellUser,
  type ShellWorkspace,
} from "../ui";
import { AccountMenu } from "../areas/workspace/account-menu";
import { useAreaLevels } from "../areas/workspace/roles-access";
import { areaOfPath, areaOfSection } from "../areas/workspace/roles-model";
import { settingsGroups } from "../areas/workspace/settings-pages";
import { paths } from "../paths";
import { preloadArea } from "../area-loaders";
import { useWatchedJobs } from "../areas/ontology/use-watched-jobs";
import type { ListOntologiesResponse } from "../../shared/wfe";
import { FeedbackButton } from "./feedback";
import {
  activeSection,
  childActive,
  granteeNav,
  navSection,
  newChat,
  onboardingNav,
  primaryNav,
  secondaryNav,
  sectionSidebars,
  sidebarBlocks,
  type NavItem,
} from "./nav";
import {
  intentDelay,
  previewIntent,
  shownPreview,
  type PreviewCue,
  type PreviewIntent,
} from "./page-preview-model";
import { usePreviewsSetting } from "./page-preview-setting";
import { useShell } from "./context";
import { ChromeBoundary } from "./ErrorBoundary";
import {
  SECTION_MIN_HEIGHT,
  SECTION_OFFSET_DEFAULT,
  SECTION_OFFSET_KEY,
  clampSectionOffset,
  maxSectionOffset,
  storedSectionOffset,
} from "./section-offset";
import type { SectionId, SidebarSection } from "./types";

// The generations and loads this browser started, followed from any page
// (the Ontology area's), above Feedback: its code loads once there is one.
// Then, for owners and admins, the nudge to the load with the most cards to
// decide (the Reviews area's).
const JobDock = lazy(() =>
  import("../areas/ontology/job-dock").then((m) => ({ default: m.JobDock })),
);
const ReviewNudge = lazy(() =>
  import("../areas/reviews/nudge").then((m) => ({ default: m.ReviewNudge })),
);
// The sections' page previews (page-preview.tsx), loaded once the pointer
// first comes to the sidebar, or the focus to a section's link.
const loadPreview = () => import("./page-preview"),
  PagePreview = lazy(loadPreview);

/** What a section's link does for its page preview. */
type PreviewBindings = {
  onPointerEnter: (e: PointerEvent<HTMLElement>) => void;
  onPointerLeave: () => void;
  onPointerDown: () => void;
  onClick: () => void;
  onFocus: (e: FocusEvent<HTMLElement>) => void;
  onBlur: (e: FocusEvent<HTMLElement>) => void;
};

/** Which preview shows, and whether the sections' pages are being kept. */
type PreviewState = { intent: PreviewIntent<SectionId>; warm: boolean };

/**
 * The previews' state, outside React's: a hover cue re-renders the card
 * (PreviewHost) alone, never the sidebar, its links or its threads. Each
 * link's handlers are made once, so the links never change with it.
 */
function createPreviews() {
  let state: PreviewState = { intent: { at: "idle" }, warm: false };
  const listeners = new Set<() => void>(),
    anchors = new Map<SectionId, HTMLElement>(),
    bindings = new Map<SectionId, PreviewBindings>();
  const set = (next: PreviewState) => {
    if (next === state) return;
    state = next;
    listeners.forEach((l) => l());
  };
  const cue = (c: PreviewCue<SectionId>) => {
    const intent = previewIntent(state.intent, c);
    if (intent !== state.intent) set({ ...state, intent });
  };
  const warm = () => {
    if (!state.warm) set({ ...state, warm: true });
  };
  const enter = (id: SectionId, el: HTMLElement) => {
    anchors.set(id, el);
    warm();
    cue({ type: "enter", key: id });
  };
  const bind = (id: SectionId): PreviewBindings => {
    const known = bindings.get(id);
    if (known) return known;
    const made: PreviewBindings = {
      onPointerEnter: (e) => {
        if (e.pointerType !== "touch") enter(id, e.currentTarget);
      },
      onPointerLeave: () => cue({ type: "leave" }),
      onPointerDown: () => cue({ type: "close" }),
      // Enter on the page already open moves no address.
      onClick: () => cue({ type: "close" }),
      onFocus: (e) => {
        if (e.currentTarget.matches(":focus-visible"))
          enter(id, e.currentTarget);
      },
      // A press on the card takes the focus: the pointer holds it there.
      onBlur: (e) => {
        if (
          !(
            e.relatedTarget instanceof Element &&
            e.relatedTarget.closest(".hf-preview")
          )
        )
          cue({ type: "leave" });
      },
    };
    bindings.set(id, made);
    return made;
  };
  return {
    subscribe: (l: () => void) => {
      listeners.add(l);
      return () => void listeners.delete(l);
    },
    get: () => state,
    anchor: (id: SectionId) => anchors.get(id) ?? null,
    cue,
    warm,
    bind,
  };
}
type Previews = ReturnType<typeof createPreviews>;

/**
 * The sidebar's page previews: resting on a section's link, the pointer
 * (a mouse's or a pen's) or the keyboard's focus opens its preview after a
 * moment, beside the link; once one is open, another link switches after a
 * shorter one, so the rows the pointer crosses on its way to the card don't.
 * Leaving the link and the card closes it, after a moment for the pointer
 * to reach the card; so do Escape, a press or click on a link and a
 * navigation. Only where a pointer hovers finely (`enabled`: not on a touch
 * screen, in the phone's drawer or while onboarding), unless this browser
 * turned them off in Settings › Appearance (usePreviewsSetting); without
 * them the rail's links have their titles back. Every section previews, the
 * one open too: its link may open another page of it (a new chat, the
 * overview). The pointer coming to the sidebar starts rendering the
 * sections' pages, hidden, so a card shows its page drawn already.
 */
function usePagePreviews(enabled: boolean, items: NavItem[]) {
  const [previews] = useState(createPreviews);
  useEffect(() => {
    if (!enabled) previews.cue({ type: "close" });
  }, [enabled, previews]);
  return {
    bind: (n: NavItem) => (enabled ? previews.bind(n.id) : undefined),
    // A finger opens no card, so it builds no page either.
    warm: enabled
      ? (e: PointerEvent<HTMLElement>) => {
          if (e.pointerType !== "touch") previews.warm();
        }
      : undefined,
    card: enabled && <PreviewHost previews={previews} items={items} />,
  };
}

/**
 * The card: the only part of the sidebar a hover cue re-renders. Its code
 * and the sections' pages load once warm (the pointer came to the sidebar);
 * until then it renders nothing.
 */
function PreviewHost({
  previews,
  items,
}: {
  previews: Previews;
  items: NavItem[];
}) {
  const { intent, warm } = useSyncExternalStore(
      previews.subscribe,
      previews.get,
    ),
    { pathname } = useLocation(),
    { id: workspace } = useWorkspace(),
    key = shownPreview(intent),
    shown = (key && items.find((n) => n.id === key)) || null,
    live = intent.at !== "idle";
  useEffect(() => {
    const ms = intentDelay(intent);
    if (ms === null) return;
    const timer = setTimeout(() => previews.cue({ type: "elapsed" }), ms);
    return () => clearTimeout(timer);
  }, [intent, previews]);
  useEffect(() => previews.cue({ type: "close" }), [pathname, previews]);
  // Escape closes it, or stops it opening, and is the page's no more.
  useEffect(() => {
    if (!live) return;
    const key = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      e.preventDefault();
      previews.cue({ type: "close" });
    };
    document.addEventListener("keydown", key);
    return () => document.removeEventListener("keydown", key);
  }, [live, previews]);
  if (!warm) return null;
  return (
    <ChromeBoundary name="Page preview" fallback={null}>
      <Suspense fallback={null}>
        {/* Keyed by workspace: another workspace's pages start afresh. */}
        <PagePreview
          key={workspace}
          items={items}
          shown={shown}
          anchor={key && previews.anchor(key)}
          onHold={() => previews.cue({ type: "hold" })}
          onLeave={() => previews.cue({ type: "leave" })}
          onOpen={() => previews.cue({ type: "close" })}
        />
      </Suspense>
    </ChromeBoundary>
  );
}

/**
 * The jobs this browser follows, then the nudge to the load with the most
 * cards to decide: at the labelled sidebar's foot, and at a section
 * sidebar's (Shell.tsx), so they show beside the rail too.
 */
export function SidebarCards() {
  const { id, onboarding, grantee, role } = useWorkspace(),
    watching = useWatchedJobs(id).length > 0,
    // Across the top of the page, the banner says what to do meanwhile.
    usedUp = !!useAllowance().words;
  // A subgraph plan waiting for a person shows in the dock too: from the
  // ontology list the app has read (ontologyQueries.list's key), never
  // read for this alone.
  const planHolds = !!useQuery<ListOntologiesResponse>({
    queryKey: [id, "ontologies"],
    enabled: false,
  }).data?.ontologies?.some((o) => o.livePlan?.state === "holding");
  return (
    <>
      {(watching || planHolds) && (
        <ChromeBoundary name="Jobs in progress" fallback={null}>
          <Suspense fallback={null}>
            <JobDock />
          </Suspense>
        </ChromeBoundary>
      )}
      {!onboarding && !grantee && canManage(role) && (
        <ChromeBoundary name="Cards to review" fallback={null}>
          <Suspense fallback={null}>
            <ReviewNudge />
          </Suspense>
        </ChromeBoundary>
      )}
      {!usedUp && <PlanLine />}
    </>
  );
}

/** Helix's mark (helix-website's favicon), in the text's color. */
function HelixMark() {
  return (
    <svg viewBox="0 0 428 428" aria-hidden>
      <path d="M0 293L67 248V428H0V293Z" />
      <path d="M428 135.75L361 181V0H428V135.75Z" />
      <path d="M67 181H361V248H67V181Z" />
      <path d="M0 135.75L67 181V157H277V146H338.5V135H67V111H216V100H277.5V89H67V65H153V54H214.5V43H67V22H110V11H171.5V0L67 0H0V135.75Z" />
      <path d="M428 293L361 248V272H152.387V283H91V294H361V318H212.84V329H151V340H361V363H276.5V374H215V385H361V406H318.794V417H257V428H361H428V293Z" />
    </svg>
  );
}

// A section's link. In the rail its name is hidden but still names it, and
// its page preview (else its title) shows the name.
function NavLink({
  n,
  active,
  current,
  rail,
  onNavigate,
  preview,
}: {
  n: NavItem;
  active: boolean;
  current: boolean;
  rail: boolean;
  onNavigate?: () => void;
  preview?: PreviewBindings;
}) {
  return (
    <Link
      to={n.to}
      className={cx("hf-nav-link", active && "is-active")}
      title={rail && !preview ? n.label : undefined}
      aria-current={current ? "page" : undefined}
      {...preview}
      // The area's code starts loading on intent, previews on or off.
      onPointerEnter={(e) => {
        preview?.onPointerEnter(e);
        if (e.pointerType !== "touch") preloadArea(n.to);
      }}
      onPointerDown={() => {
        preview?.onPointerDown();
        preloadArea(n.to);
      }}
      onFocus={(e) => {
        preview?.onFocus(e);
        preloadArea(n.to);
      }}
      onClick={() => {
        preview?.onClick();
        onNavigate?.();
      }}
    >
      <n.icon size={17} aria-hidden />
      <span className="hf-nav-text">{n.label}</span>
    </Link>
  );
}

function NavLinks({
  items,
  label,
  rail,
  onNavigate,
  preview,
}: {
  items: NavItem[];
  label: string;
  rail: boolean;
  // Closes the mobile drawer, also when a link opens the page already shown.
  onNavigate?: () => void;
  preview: (n: NavItem) => PreviewBindings | undefined;
}) {
  const { pathname } = useLocation(),
    section = navSection(activeSection(pathname));
  return (
    <ul className="hf-nav-list" aria-label={label}>
      {items.map((n) => {
        const active = section === n.id,
          children = rail ? [] : n.children(pathname);
        return (
          <li key={n.id}>
            <NavLink
              n={n}
              active={active}
              current={active && (pathname === n.to || !children.length)}
              rail={rail}
              onNavigate={onNavigate}
              preview={preview(n)}
            />
            {active && !!children.length && (
              <ul className="hf-subnav">
                {children.map((c) => {
                  const on = childActive(pathname, c);
                  return (
                    <li key={c.to}>
                      <Link
                        to={c.to}
                        onClick={onNavigate}
                        className={cx("hf-subnav-link", on && "is-active")}
                        aria-current={on ? "page" : undefined}
                      >
                        <span>{c.label}</span>
                      </Link>
                    </li>
                  );
                })}
              </ul>
            )}
          </li>
        );
      })}
    </ul>
  );
}

// What the sidebar shows under the sections (sidebarBlocks: the section's
// own content, then the threads), one region that scrolls, with the line
// above it a handle: a pointer, a finger or the keys move it, between right
// under the sections and what the content keeps (section-offset.ts). What
// was chosen stays stored while a short window can't give it, so a taller
// one has it back.
function SectionSplit({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  const split = useRef<HTMLDivElement>(null),
    sectionId = useId(),
    [stored, setStored] = useStoredState(SECTION_OFFSET_KEY, ""),
    [room, setRoom] = useState(0),
    offset = clampSectionOffset(storedSectionOffset(stored), room);
  // The offset is the split's own top padding, so its height doesn't follow it.
  useLayoutEffect(() => {
    const el = split.current!;
    setRoom(el.clientHeight);
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => setRoom(el.clientHeight));
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  return (
    <div
      ref={split}
      className="hf-sidebar-split"
      style={{ minHeight: SECTION_MIN_HEIGHT, paddingTop: offset }}
    >
      <div className="hf-sidebar-pane">
        <Splitter
          side="top"
          label={`Resize ${label}`}
          value={offset}
          min={0}
          max={maxSectionOffset(room)}
          defaultValue={SECTION_OFFSET_DEFAULT}
          controls={sectionId}
          valueText={(o) => `${label} start ${o} pixels below the sections`}
          onPreview={(o) => {
            if (split.current) split.current.style.paddingTop = `${o}px`;
          }}
          onCommit={(o) =>
            setStored(o === SECTION_OFFSET_DEFAULT ? "" : String(o))
          }
        />
        <div id={sectionId} className="hf-sidebar-section">
          {children}
        </div>
      </div>
    </div>
  );
}

/**
 * The sidebar: labelled while the open section has no panel, else the rail
 * of icons beside the section's own sidebar (Shell.tsx), on a desk and in a
 * phone's drawer. They are one column of rows, each an icon in a 36px slot
 * on the rail's centre line and its name after it, so going between them
 * eases the width and fades the names while every icon stays put; in the
 * rail the names are hidden but still name each row (and show in its page
 * preview, else its tooltip, its title). A section's link previews its
 * page (usePagePreviews). Top to bottom: the mark, the drawer's close
 * button, New chat, a button (New thread without Founder: Ask's page,
 * which has no link of its own; newChat), the sections, what the sidebar
 * shows under them (labelled only, sidebarBlocks: the open section's own
 * content, as Agents' list, then the threads, wherever the section has no
 * panel), then the jobs this browser follows (labelled only: the section's
 * sidebar has them beside the rail), then the foot, held to the bottom:
 * Founder's dock (a column's icon, as Founder's page wears the agent's;
 * first, as Founder's page has none, so the rows under it stay put),
 * Feedback, settings and the account, whose menu also switches workspace.
 * The command palette has no row: ⌘K
 * (Shell.tsx) opens it, or the phone's bar. While the workspace is
 * onboarding it holds only the mark, the way back to the
 * onboarding, Feedback and the account; for a grantee, no Connectors or
 * settings, and only New chat, Dashboards, Ontologies and the Explorer.
 */
export function Sidebar({
  workspaces,
  current,
  user,
  rail = false,
  onClose,
  onSwitch,
}: {
  workspaces: ShellWorkspace[];
  current: ShellWorkspace;
  user: ShellUser;
  rail?: boolean;
  // In a drawer: its close button, pressed by every link too.
  onClose?: () => void;
  onSwitch: (id: string) => void;
}) {
  const shell = useShell(),
    { onboarding, grantee, role } = useWorkspace(),
    { pathname, search } = useLocation(),
    // What the user's role has Hidden (Settings › Roles) has no link; where
    // that is Settings' own pages, Settings opens Usage's pages where they
    // show, else Appearance.
    levels = useAreaLevels(),
    shows = (id: SectionId) => levels(areaOfSection(id)) !== "hidden",
    settingsTo = shows("settings")
      ? paths.settings()
      : settingsGroups(role, grantee)
          .flatMap((g) => g.pages)
          .map((p) => paths.settings(p.tab))
          .find(
            (to) => areaOfPath(to) && levels(areaOfPath(to)) !== "hidden",
          ) || paths.settings("appearance"),
    shown = navSection(activeSection(pathname)),
    chat = newChat(pathname, search),
    // Ask's threads only where the role has Ask, a section's own only
    // where it has the section.
    blocks =
      onboarding || rail
        ? []
        : sidebarBlocks(pathname).filter((b) =>
            b === sectionSidebars.ask
              ? shows("ask")
              : levels(areaOfPath(pathname)) !== "hidden",
          ),
    hovers = useMedia("(hover: hover) and (pointer: fine)"),
    [previewsOn] = usePreviewsSetting(),
    ended = usePlanEnded(),
    sections = onboarding
      ? [
          ...onboardingNav,
          // What the wizard connected, once the plan has ended and the
          // wizard is no way to it.
          ...primaryNav.filter((n) => ended && n.id === "data" && shows(n.id)),
        ]
      : (grantee ? granteeNav : primaryNav).filter((n) => shows(n.id)),
    settings = secondaryNav.map((n) => ({ ...n, to: settingsTo })),
    previews = usePagePreviews(
      previewsOn && hovers && !onClose && !onboarding,
      grantee ? sections : [...sections, ...settings],
    );
  // In the phone's drawer: it closes as the drawer's own controls do.
  const dismiss = useDialogDismiss();
  const close = onClose && (
    <button
      type="button"
      className="hf-btn hf-btn--ghost hf-btn--md hf-btn--icon hf-side-close"
      aria-label="Close navigation"
      title="Close navigation"
      data-autofocus
      onClick={dismiss ?? onClose}
    >
      <X size={18} aria-hidden />
    </button>
  );
  const label = FOUNDER ? "New chat" : "New thread";
  return (
    <div
      className={cx("hf-sidebar-inner", rail && "is-rail")}
      onPointerEnter={previews.warm}
    >
      <div className="hf-brand-row">
        <Link
          to="/"
          className="hf-nav-link hf-brand-link"
          aria-label="Helix Foundry home"
          onClick={onClose}
        >
          <HelixMark />
          <span className="hf-brand-name hf-nav-text">
            helix<span>foundry</span>
          </span>
        </Link>
        {!rail && close}
      </div>
      {rail && close}
      {!onboarding && shows("ask") && (
        <Link
          to={chat.to}
          className={cx("hf-nav-link hf-new-chat", chat.current && "is-active")}
          title={rail ? label : undefined}
          aria-current={chat.current ? "page" : undefined}
          onClick={onClose}
        >
          <SquarePen size={17} aria-hidden />
          <span className="hf-nav-text">{label}</span>
        </Link>
      )}
      <nav
        aria-label="Main navigation"
        className={cx("hf-nav", blocks.length > 0 && "has-section")}
      >
        <NavLinks
          items={sections}
          label="Workspace"
          rail={rail}
          onNavigate={onClose}
          preview={previews.bind}
        />
        {!blocks.length && <div className="hf-nav-spacer" />}
      </nav>
      {blocks.length > 0 && (
        <SectionSplit label={blocks.map((b) => b.label).join(" and ")}>
          {blocks.map((b) => (
            <SidebarBlock key={b.label} block={b} onNavigate={onClose} />
          ))}
        </SectionSplit>
      )}
      {!rail && (
        <div className="hf-sidebar-cards">
          <SidebarCards />
        </div>
      )}
      <div className="hf-sidebar-foot">
        {shell.assistant.available && (
          <button
            type="button"
            className={cx(
              "hf-nav-link hf-dock-toggle",
              shell.assistant.open && "is-active",
            )}
            aria-label="Founder side chat"
            aria-pressed={shell.assistant.open}
            aria-keyshortcuts={ariaKeys("mod+J")}
            title={
              rail ? `Founder side chat (${formatKeys("mod+J")})` : undefined
            }
            onClick={() => {
              onClose?.();
              shell.assistant.toggle("button");
            }}
          >
            <PanelRight size={17} aria-hidden />
            <span className="hf-nav-text">Side chat</span>
            <Kbd combo="mod+J" className="hf-nav-kbd" />
          </button>
        )}
        <FeedbackButton rail={rail} />
        {!onboarding &&
          !grantee &&
          settings.map((n) => (
            <NavLink
              key={n.id}
              n={n}
              active={shown === n.id}
              current={shown === n.id}
              rail={rail}
              onNavigate={onClose}
              preview={previews.bind(n)}
            />
          ))}
        <div className="hf-account-row">
          <AccountMenu
            user={user}
            current={current}
            workspaces={workspaces}
            onSwitch={onSwitch}
          />
        </div>
      </div>
      {previews.card}
    </div>
  );
}

// One block of what the sidebar shows under the sections, named by its
// label; one that fails or is loading leaves the others be.
function SidebarBlock({
  block,
  onNavigate,
}: {
  block: SidebarSection;
  onNavigate?: () => void;
}) {
  return (
    <section className="hf-sidebar-block" aria-label={block.label}>
      <ChromeBoundary
        name={block.label}
        fallback={
          <p className="hf-section-panel-note">
            This part of the sidebar hit a problem. Reload to try again.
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
          <block.component onNavigate={onNavigate} />
        </Suspense>
      </ChromeBoundary>
    </section>
  );
}
