import "./page-preview.css";
import {
  Activity,
  Suspense,
  memo,
  startTransition,
  useContext,
  useEffect,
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
import {
  QueryClient,
  QueryClientContext,
  useQueryClient,
} from "@tanstack/react-query";
import { FOUNDER } from "../../shared/deployment";
import { PreviewContext, SkeletonText, cx } from "../kit";
import { WorkspaceRoutes } from "../routes";
import { WorkspaceContext, useWorkspace } from "../ui";
import { paths } from "../paths";
import { ontologyQueries } from "../areas/ontology/queries";
import { lastOntology } from "../areas/ontology/last-ontology";
import type { ListOntologiesResponse } from "../../shared/wfe";
import { PanelSlotContext, ShellContext } from "./context";
import { ChromeBoundary } from "./ErrorBoundary";
import { activeSection, type NavItem } from "./nav";
import type { SectionId } from "./types";
import {
  placeBeside,
  previewAt,
  previewNavigator,
  type PreviewAt,
} from "./page-preview-model";

// The sidebar's page previews, beside the sidebar's links to them
// (Sidebar.tsx opens them): the section's name and what a click does, over
// the page the link opens, live and in miniature. The page renders from the
// app's own route table, with the app's query cache, so what it reads is
// what the click shows at once. Its address is its own: a redirect moves it,
// never the real one, and it is inert and hidden from assistive tech.
// Inside, usePreview() is true, and every mount-time side effect that would
// leave a trace (the title and recents, what pages store, analytics,
// dialogs, global keys, the shell's panel, toasts) checks it. The card is
// one link, opening the section as its sidebar link does.
//
// Hovering has to stay smooth, so a page is never built while the pointer
// waits on it. Every section's page is rendered once, ahead of time, in a
// hidden <Activity> (React renders it at idle priority, a slice at a time,
// and runs none of its effects), and kept: showing a card only reveals its
// page, and closing or switching only hides it again, which also stops its
// effects (subscriptions, polling) until it shows. Its queries read the
// cache as it is and fetch only what was never read (previewClient), so a
// page doesn't draw twice as its data comes back.

const noop = () => {};

// The page's virtual size, drawn at the card's width.
const PAGE_WIDTH = 1280,
  CARD_WIDTH = 360;

// How long a kept page may stay hidden and still be shown as it is. A hidden
// page holds no subscription, so the cache drops its queries no other page
// reads once they go unused for its gcTime (5 minutes), and its observers
// would then show a query the cache no longer holds; past this it is built
// again as it shows.
const KEPT_MS = 4 * 60_000;

// The app's query client, as a preview's pages read it: the same cache, but
// a page shown in a card never fetches again what it holds already (the
// card shows what the click would show at once), and refetches on no focus
// or reconnect. Only options an observer reads differ from the app's: every
// observer writes its options onto the shared query, whose own fetches
// (the app's invalidations) read the query-level ones (retry, gcTime). Given
// as the context's value alone, never mounted (QueryClientProvider would
// subscribe it to focus and network events beside the app's own client).
const previewClients = new WeakMap<QueryClient, QueryClient>();
function previewClient(app: QueryClient): QueryClient {
  const known = previewClients.get(app);
  if (known) return known;
  const defaults = app.getDefaultOptions(),
    client = new QueryClient({
      queryCache: app.getQueryCache(),
      mutationCache: app.getMutationCache(),
      defaultOptions: {
        ...defaults,
        queries: {
          ...defaults.queries,
          refetchOnMount: false,
          refetchOnWindowFocus: false,
          refetchOnReconnect: false,
          retryOnMount: false,
        },
      },
    });
  previewClients.set(app, client);
  return client;
}

/**
 * Where a section's link lands, for the pages that redirect as they open:
 * a page rendered ahead of time is hidden, which runs no effects, so no
 * redirect, and would make its first showing render the page it lands on.
 * Agents open a new agent, Ontologies the ontology last opened, else the
 * newest (OpenOntology's rule, read from the cache as it stands). Any other
 * link, and Ontologies before its list is read, lands where it points.
 */
function landing(to: string, ws: string, queries: QueryClient): string {
  if (to === "/agents") return paths.newAutomation();
  if (to !== "/ontology") return to;
  const list =
      queries.getQueryData<ListOntologiesResponse>(
        ontologyQueries.list(ws).queryKey,
      )?.ontologies || [],
    last = lastOntology(ws),
    open = list.find((o) => o.id === last) ?? list[0];
  return open ? paths.ontology(open.id) : to;
}

/**
 * The section's page, at `to`, in miniature. Memoised: the card's hover
 * cues re-render its parent, and nothing here changes with them. A move of
 * its own address (a redirect) renders as a transition, so it never blocks
 * the pointer.
 */
const Miniature = memo(function Miniature({ to }: { to: string }) {
  const outer = useContext(UNSAFE_NavigationContext),
    workspace = useWorkspace(),
    queries = previewClient(useQueryClient());
  const [at, setAt] = useState<PreviewAt>(() => previewAt(to));
  const navigation = useMemo(
    () => ({
      ...outer,
      navigator: previewNavigator(outer.navigator, (next) =>
        startTransition(() => setAt(next)),
      ),
    }),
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
  const docked = FOUNDER && activeSection(at.pathname) !== "ask";
  const quietShell = useMemo(
    () => ({
      openPalette: noop,
      togglePanel: noop,
      assistant: {
        available: docked,
        open: false,
        toggle: noop,
        compose: noop,
      },
    }),
    [docked],
  );
  const quietWorkspace = useMemo(
    () => ({ ...workspace, notify: noop }),
    [workspace],
  );
  return (
    <div className="hf-preview-frame" inert>
      <div
        className="hf-app hf-preview-page"
        style={{ transform: `scale(${CARD_WIDTH / PAGE_WIDTH})` }}
      >
        <PreviewContext.Provider value>
          <QueryClientContext.Provider value={queries}>
            <ShellContext.Provider value={quietShell}>
              <PanelSlotContext.Provider value={null}>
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
              </PanelSlotContext.Provider>
            </ShellContext.Provider>
          </QueryClientContext.Provider>
        </PreviewContext.Provider>
      </div>
    </div>
  );
});

/**
 * The card, in the top layer at the end of <body>, so nothing clips it and
 * the page's own elements stay first by id. It holds a page for each of
 * `items` (the sections the sidebar previews), each rendered ahead of time
 * and kept, and shows `shown`'s beside `anchor` (its sidebar link), or
 * nothing. The pointer on it keeps it open (`onHold`) until it leaves
 * (`onLeave`); a click opens the section (`onOpen` runs first). Only an open
 * card is `page-preview` to the tests.
 */
export default function PagePreview({
  items,
  shown,
  anchor,
  onHold,
  onLeave,
  onOpen,
}: {
  items: NavItem[];
  shown: NavItem | null;
  anchor: HTMLElement | null;
  onHold: () => void;
  onLeave: () => void;
  onOpen: () => void;
}) {
  const card = useRef<HTMLDivElement>(null),
    open = !!shown && !!anchor,
    { id: ws } = useWorkspace(),
    queries = useQueryClient();
  // The sections whose pages are kept: the one shown at once, then the
  // others one at a time while the browser is idle, so building them never
  // holds up a frame the pointer is in.
  const [kept, setKept] = useState<ReadonlySet<SectionId>>(
    () => new Set(shown ? [shown.id] : []),
  );
  // When each kept page was last hidden (or built hidden), and how many
  // times each was built again for being hidden too long.
  const hiddenSince = useRef(new Map<SectionId, number>()),
    [builds, setBuilds] = useState<Partial<Record<SectionId, number>>>({});
  const shownId = shown?.id;
  useEffect(() => {
    if (!shownId) return;
    const since = hiddenSince.current.get(shownId);
    if (since !== undefined && Date.now() - since > KEPT_MS)
      setBuilds((b) => ({ ...b, [shownId]: (b[shownId] ?? 0) + 1 }));
    setKept((k) => (k.has(shownId) ? k : new Set(k).add(shownId)));
    const hidden = hiddenSince.current;
    return () => void hidden.set(shownId, Date.now());
  }, [shownId]);
  const next = items.find((n) => !kept.has(n.id))?.id;
  useEffect(() => {
    if (!next) return;
    const keep = () => {
      hiddenSince.current.set(next, Date.now());
      setKept((k) => new Set(k).add(next));
    };
    if (!window.requestIdleCallback) {
      const timer = setTimeout(keep, 200);
      return () => clearTimeout(timer);
    }
    const idle = requestIdleCallback(keep, { timeout: 2000 });
    return () => cancelIdleCallback(idle);
  }, [next]);
  // Shown in the top layer while open; hidden (and display: none) when not.
  useLayoutEffect(() => {
    if (!open) return;
    const el = card.current!;
    try {
      el.showPopover?.();
    } catch {
      /* already shown, or no Popover API: position: fixed still applies */
    }
    return () => {
      try {
        el.hidePopover?.();
      } catch {
        /* already hidden */
      }
    };
  }, [open]);
  // Beside the link it previews, moved to the next one's as it switches.
  useLayoutEffect(() => {
    const el = card.current!;
    if (!anchor || !open) return;
    // What sits above the shell doesn't change while the card shows.
    const shellTop =
      parseFloat(
        getComputedStyle(document.documentElement).getPropertyValue(
          "--hf-shell-top",
        ),
      ) || 0;
    const place = () => {
      const head = el.querySelector<HTMLElement>(".hf-preview-head"),
        { top, bottom, right } = anchor.getBoundingClientRect(),
        edge = anchor.closest("aside")?.getBoundingClientRect().right ?? right;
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
    // A scroll or resize moves it once a frame at most; a scroll inside the
    // card moves nothing.
    let frame = 0;
    const later = (e: Event) => {
      if (frame || (e.target instanceof Node && el.contains(e.target))) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        place();
      });
    };
    window.addEventListener("resize", later);
    window.addEventListener("scroll", later, true);
    return () => {
      cancelAnimationFrame(frame);
      window.removeEventListener("resize", later);
      window.removeEventListener("scroll", later, true);
    };
  }, [open, anchor]);
  return createPortal(
    <div
      ref={card}
      popover="manual"
      className={cx("hf-preview", open && "is-open")}
      aria-hidden
      data-testid={open ? "page-preview" : undefined}
      data-replay-block
      onPointerEnter={onHold}
      onPointerLeave={onLeave}
    >
      <div className="hf-preview-head">
        {shown && (
          <>
            <shown.icon size={15} aria-hidden />
            <span className="hf-preview-name">{shown.label}</span>
            <span className="hf-preview-hint">{shown.hint}</span>
          </>
        )}
      </div>
      {items
        .filter((n) => kept.has(n.id) || n.id === shown?.id)
        .map((n) => {
          // Where it lands may change (another ontology opened since): its
          // page then starts afresh.
          const to = landing(n.to, ws, queries);
          return (
            <Activity
              key={`${n.id} ${to} ${builds[n.id] ?? 0}`}
              mode={open && shown!.id === n.id ? "visible" : "hidden"}
            >
              <Miniature to={to} />
            </Activity>
          );
        })}
      {shown && (
        <Link
          to={shown.to}
          className="hf-preview-link"
          aria-label={`Open ${shown.label}`}
          tabIndex={-1}
          onClick={onOpen}
        />
      )}
    </div>,
    document.body,
  );
}
