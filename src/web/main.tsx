"use client";

import {
  StrictMode,
  Suspense,
  lazy,
  useContext,
  useEffect,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import {
  BrowserRouter,
  Navigate,
  Route,
  Routes,
  UNSAFE_LocationContext as LocationContext,
  useLocation,
  useNavigate,
} from "react-router-dom";
import {
  QueryClient,
  QueryClientProvider,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { LOCAL, SELF_HOSTED, TEAM } from "../shared/deployment";
import { FOUNDRY_PLAN_ENDED, type WhoamiResponse } from "../shared/wfe";
import { signInPath } from "../shared/return-path";
import {
  identifyUser,
  pageViewed,
  signedIn,
  trackEvent,
  workspaceOpened,
} from "./analytics";
import { ApiError, errorText, refusedFor, warmCsrfToken } from "./api";
import { preloadArea, preloadAreasWhenIdle } from "./area-loaders";
import { Button, QueuedWhy, SkeletonText, Toaster, useToasts } from "./kit";
import { Shell } from "./shell/Shell";
import { Opening, ShellSkeleton } from "./shell/shell-skeleton";
import { entryKey } from "./shell/route-pending";
import { ChromeBoundary, RouteErrorBoundary } from "./shell/ErrorBoundary";
import { StarPrompt } from "./shell/star-prompt";
import { prefetchPage } from "./page-queries";
import { WorkspaceRoutes } from "./routes";
import { applyTheme, readTheme } from "./shell/theme";
import { currentFont } from "./shell/font";
import {
  SignInPage,
  SignedInAs,
  TeamSignInPage,
  VerifyEmailPage,
} from "./sign-in";
import { InvitedPage } from "./invited";
import { ForgotPasswordPage, ResetPasswordPage, SignUpPage } from "./password";
import { WorkspacePicker } from "./areas/workspace/picker";
import { myAccessQuery } from "./areas/workspace/access-api";
import { planQuery, planSummary } from "./areas/workspace/plan";
import { AllowanceBanner } from "./areas/workspace/allowance";
import { PlanRefused } from "./areas/workspace/plan-ended";
import { rolesQuery } from "./areas/workspace/roles-api";
import { PageScope } from "./areas/workspace/roles-access";
import { ontologyQueries } from "./areas/ontology/queries";
import { captureCallback, tabStorage } from "./areas/data/sign-ins";
import {
  WorkspaceContext,
  canManage,
  type ShellUser,
  type ShellWorkspace,
  type WorkspaceValue,
} from "./ui";
import {
  chooseWorkspace,
  chosenWorkspace,
  likelyWorkspace,
  shellUser,
  shellWorkspaces,
  whoamiQuery,
  workspacesBesideWhoami,
  workspacesQuery,
} from "./workspaces";

// The Foundry single-page app, which src/app/(app)/[...slug] renders. It runs
// in the browser only: the server renders the frame a page opens on, and
// names this module's files in the HTML.
// Signed out: the sign-in page. Signed in: the workspace picker until a
// workspace is chosen, then the shell and each area's routes, or, while the
// workspace has no ontology, only the onboarding's. A local build
// (src/shared/deployment.ts) is always signed in and has no sign-in page.

// What the app does as it starts, before it renders anything of its own. Not
// as this module loads: Next then has yet to start, and writes the URL it
// found over any set before it does.
//
// A provider's return from connecting a source by signing in brings a
// single-use code in the URL: it moves into this tab's sign-in, and the URL
// becomes the bare callback, before any call (./areas/data/sign-ins.ts).
// Slack's returns move earlier still, in the root layout's <head>
// (./areas/workspace/slack-return.ts, SLACK_RETURN_BOOT).
function start() {
  applyTheme(readTheme());
  // Starts the font's watcher, so every page follows a choice made in
  // another tab, not only those that offer or draw the font.
  currentFont();
  captureCallback(window.location, tabStorage(), (path) =>
    window.history.replaceState(window.history.state, "", path),
  );
}

// The shell's notice of connectors that need signing in again: the Data
// area's.
const AccountBreaks = lazy(() =>
  import("./areas/data/account-breaks").then((m) => ({
    default: m.AccountBreaks,
  })),
);
function RouteFallback() {
  return (
    <div className="hf-page hf-page--default" aria-busy="true">
      <SkeletonText lines={5} />
    </div>
  );
}
function Centered({ children }: { children: ReactNode }) {
  return <div className="hf-app hf-center">{children}</div>;
}
function GateError({
  text,
  retry,
  email,
}: {
  text: string;
  retry: () => void;
  // The signed-in user's, when known; Sign out is offered either way.
  email?: string;
}) {
  return (
    <Centered>
      <div className="hf-gate-error">
        <p role="alert">{text}</p>
        <Button onClick={retry}>Retry</Button>
        <SignedInAs email={email} />
      </div>
    </Centered>
  );
}

// Loads the other pages' code once this renders, or `after` milliseconds
// later. One sits inside the page's Suspense boundary, so it renders with
// the page, its code in; another beside it is the fallback for a page that
// failed (loading what is loaded again does nothing).
function PreloadOtherPages({ after = 0 }: { after?: number }) {
  useEffect(() => {
    if (!after) return preloadAreasWhenIdle();
    let stop = () => {};
    const id = setTimeout(() => (stop = preloadAreasWhenIdle()), after);
    return () => {
      clearTimeout(id);
      stop();
    };
  }, [after]);
  return null;
}

// The chosen workspace's shell and pages, once its ontologies are read: with
// none, it is onboarding. A list that couldn't be read leaves its pages to
// say so. Hosted, what the user reads through source grants is read first:
// a grantee sees only Ask and the ontologies its grants cover, never the
// onboarding. If it can't be read, the user is taken as no grantee: the WFE
// still refuses what a grantee can't do.
//
// Hosted, the workspace's plan is read too, by everyone but a grantee, who
// can't: the read is what starts a new workspace's trial. Only the
// onboarding waits for it, since a workspace given no trial shows why in
// place of the wizard; if it can't be read, nothing waits.
type WorkspaceAppProps = {
  workspaces: ShellWorkspace[];
  current: ShellWorkspace;
  user: ShellUser;
  onSwitch: (id: string) => void;
  notify: WorkspaceValue["notify"];
};

// Switching workspaces keeps the shell: the one left stays on screen, its
// page dimmed and busy, until the one chosen is read, then gives way. Only
// the first workspace of a visit opens on the shell's skeleton. The one left
// keeps the URL it was on: the switch goes to the new workspace's home at
// once, and the old workspace's routes must not follow it there (they would
// redirect it to their own last ontology, or onboarding, and report a page
// view of it). The router's location context is always provided here, the
// router's own while ready, so the shell never remounts across a switch.
function WorkspaceApp(props: WorkspaceAppProps) {
  const { current } = props;
  const routed = useContext(LocationContext);
  const list = useQuery(ontologyQueries.list(current.id)),
    access = useQuery({ ...myAccessQuery(current.id), enabled: !LOCAL }),
    roles = useQuery({ ...rolesQuery(current.id), enabled: !LOCAL }),
    // An owner or admin is never a grantee, so theirs is read at once.
    planned =
      !SELF_HOSTED &&
      (canManage(current.role) || (!access.isPending && !access.data?.grantee)),
    plan = useQuery({ ...planQuery(current.id), enabled: planned });
  const ready = !(
    list.isPending ||
    (!LOCAL && (access.isPending || roles.isPending)) ||
    (planned && plan.isPending && list.data && !list.data.ontologies?.length)
  );
  const [kept, setKept] = useState<{
    workspace: ShellWorkspace;
    routed: typeof routed;
  } | null>(null);
  if (ready && (kept?.workspace !== current || kept.routed !== routed))
    setKept({ workspace: current, routed });
  const shown = ready ? { workspace: current, routed } : kept;
  if (!shown) return <ShellSkeleton />;
  return (
    <LocationContext.Provider value={shown.routed}>
      <WorkspaceView {...props} current={shown.workspace} switching={!ready} />
    </LocationContext.Provider>
  );
}

function WorkspaceView({
  workspaces,
  current,
  user,
  onSwitch,
  notify,
  switching = false,
}: WorkspaceAppProps & { switching?: boolean }) {
  const location = useLocation();
  // Read by WorkspaceApp before this shows, so these come from the cache.
  const list = useQuery(ontologyQueries.list(current.id)),
    access = useQuery({ ...myAccessQuery(current.id), enabled: !LOCAL }),
    // What each role may do (Settings › Roles), before the shell shows a
    // section the role has hidden; if it can't be read, the defaults.
    roles = useQuery({ ...rolesQuery(current.id), enabled: !LOCAL });
  const grantee = !LOCAL && !!access.data?.grantee,
    plan = useQuery({
      ...planQuery(current.id),
      enabled: !SELF_HOSTED && !grantee,
    }),
    ended = planSummary(plan.data).state === "ended",
    // A grantee reads use cases only with its Usage permission.
    workflows = !grantee || !!access.data?.workflows,
    onboarding = !grantee && !!list.data && !list.data.ontologies?.length;
  useEffect(
    () => workspaceOpened(current),
    [current.id, current.slug, current.name, current.role],
  );
  // After workspaceOpened, so the first carries the workspace.
  useEffect(() => pageViewed(), [location.pathname]);
  useEffect(() => {
    if (onboarding) trackEvent("onboarding_shown");
  }, [onboarding, current.id]);
  if (list.isPending || (!LOCAL && (access.isPending || roles.isPending)))
    return <ShellSkeleton />;
  return (
    <WorkspaceContext.Provider
      value={{
        ...current,
        user,
        onboarding,
        grantee,
        granted: access.data?.ontologyIds || [],
        partial: access.data?.partialOntologyIds || [],
        workflows,
        notify,
      }}
    >
      {/* Work queued as the plan ended waits for it. */}
      <QueuedWhy.Provider value={ended ? "starts when a card is added" : ""}>
        {!SELF_HOSTED && <PlanRefused />}
        <Shell
          workspaces={workspaces}
          current={current}
          user={user}
          onSwitch={onSwitch}
          switching={switching}
        >
          {!SELF_HOSTED && (
            <ChromeBoundary name="AI usage" fallback={null}>
              <AllowanceBanner key={current.id} />
            </ChromeBoundary>
          )}
          {/* A local or team build signs no connector in through Helix, so
            no account can break, and a grantee reads no connectors. */}
          {!SELF_HOSTED && !grantee && (
            <ChromeBoundary name="Connector notices" fallback={null}>
              <Suspense fallback={null}>
                <AccountBreaks key={current.id} />
              </Suspense>
            </ChromeBoundary>
          )}
          <PreloadOtherPages after={10_000} />
          <RouteErrorBoundary resetKey={location.pathname}>
            <Suspense fallback={<RouteFallback />}>
              <PreloadOtherPages />
              {/* Keyed by workspace: switching starts every page afresh. */}
              <div key={current.id} className="hf-route">
                {/* What the role has Hidden or at View (Settings › Roles). */}
                <PageScope>
                  <WorkspaceRoutes
                    onboarding={onboarding}
                    grantee={grantee}
                    workflows={workflows}
                  />
                </PageScope>
              </div>
            </Suspense>
          </RouteErrorBoundary>
        </Shell>
      </QueuedWhy.Provider>
    </WorkspaceContext.Provider>
  );
}

// Signed in, with the user's workspaces loaded.
function SignedIn({ me }: { me: WhoamiResponse }) {
  const location = useLocation(),
    navigate = useNavigate();
  const list = useQuery(workspacesQuery);
  const [chosen, setChosen] = useState(chosenWorkspace);
  const qc = useQueryClient();
  const toasts = useToasts();
  // A link may name its workspace (?workspace=<id>, as the Helix MCP's
  // connector links do, or its slug, as an emailed invitation does). One the
  // user belongs to opens and is remembered; the parameter then leaves the
  // URL either way.
  const linked = new URLSearchParams(location.search).get("workspace");
  // What the workspace and its page read is read beside the list, not after
  // it (WorkspaceApp and the page take it from the cache), and the CSRF token
  // the page's first unsafe call needs with it.
  useEffect(() => {
    warmCsrfToken();
    const ws = likelyWorkspace(me, linked);
    if (!ws) return;
    void qc.prefetchQuery(ontologyQueries.list(ws));
    prefetchPage(qc, ws, location);
    if (LOCAL) return;
    void qc.prefetchQuery(myAccessQuery(ws));
    void qc.prefetchQuery(rolesQuery(ws));
  }, [qc]);
  // A sign-in this tab started ends here, once the workspaces are read.
  const signedInTo =
    list.data && (list.data.workspaces?.length ? "workspace" : "onboarding");
  useEffect(() => {
    if (signedInTo) signedIn(signedInTo);
  }, [signedInTo]);
  useEffect(
    () =>
      identifyUser(me.user.id, {
        email: me.user.email,
        name: me.user.displayName,
      }),
    [me.user.id, me.user.email, me.user.displayName],
  );
  useEffect(() => {
    if (!linked || !list.data) return;
    // A redirect the page rendered (/data?add= to its form) may have moved
    // the address already: this must not take it back to the link's. One
    // that kept the parameter comes here again.
    const at = entryKey(),
      moved = at !== undefined && at !== location.key,
      params = new URLSearchParams(window.location.search);
    if (moved && params.has("workspace")) return;
    const found = shellWorkspaces(me, list.data.workspaces || []).find(
      (w) => w.id === linked || w.slug === linked,
    );
    if (found) {
      chooseWorkspace(found.id);
      setChosen(found.id);
    } else
      toasts.notify("That link is for a workspace you aren’t a member of.", {
        tone: "error",
      });
    if (moved) return;
    params.delete("workspace");
    const search = params.toString();
    // What the page arrived with (a connector's sign-in notes) stays.
    navigate(
      {
        pathname: location.pathname,
        search: search ? `?${search}` : "",
        hash: location.hash,
      },
      { replace: true, state: location.state },
    );
  }, [linked, list.data, me, location, navigate, toasts]);
  if (list.isPending) return <Opening path={location.pathname} />;
  if (list.error)
    return (
      <GateError
        text="Couldn’t load your workspaces."
        retry={() => void list.refetch()}
        email={me.user.email}
      />
    );
  const workspaces = shellWorkspaces(me, list.data.workspaces || []),
    user = shellUser(me);
  const choose = (id: string) => {
    chooseWorkspace(id);
    setChosen(id);
  };
  const selected =
    workspaces.find((w) => w.id === linked || w.slug === linked) ||
    workspaces.find((w) => w.id === chosen) ||
    (workspaces.length === 1 ? workspaces[0] : undefined);
  if (location.pathname === "/workspaces" || !selected)
    return (
      <WorkspacePicker
        email={user.email}
        workspaces={workspaces}
        onChoose={choose}
        next={
          location.pathname === "/workspaces"
            ? "/"
            : location.pathname + location.search
        }
      />
    );
  return (
    <div className="hf-app">
      <WorkspaceApp
        workspaces={workspaces}
        current={selected}
        user={user}
        onSwitch={choose}
        notify={(text, error) => {
          // PlanRefused's dialog has said so.
          if (!refusedFor(error, FOUNDRY_PLAN_ENDED))
            toasts.notify(text, { tone: error ? "error" : "info" });
        }}
      />
      <StarPrompt />
    </div>
  );
}

// Everything but /login and /login/verify needs a session: GET /v1/whoami
// decides.
function Authenticated() {
  const location = useLocation();
  const me = useQuery(whoamiQuery),
    qc = useQueryClient();
  // The workspaces are read beside the session, not after it: SignedIn
  // takes them from the cache (and reads them again if this failed).
  useEffect(() => void qc.prefetchQuery(workspacesBesideWhoami), [qc]);
  // So is the page's own code: whoami goes first, and what the code takes to
  // run fits in the wait for its answer.
  useEffect(() => preloadArea(location.pathname), []);
  if (me.isPending) return <Opening path={location.pathname} />;
  if (me.error instanceof ApiError && me.error.status === 401 && LOCAL)
    return (
      <GateError
        text="The Foundry API refused this site’s local token. Start both from the same install, with docker compose up -d."
        retry={() => void me.refetch()}
      />
    );
  // Opened on another name than the install's (127.0.0.1 for localhost, or
  // a team install's other address): the site says which one it answers.
  if (
    me.error instanceof ApiError &&
    me.error.code === "HOST_REJECTED" &&
    SELF_HOSTED
  )
    return (
      <GateError text={errorText(me.error)} retry={() => void me.refetch()} />
    );
  if (me.error instanceof ApiError && me.error.status === 401)
    return (
      <Navigate
        to={signInPath(location.pathname + location.search + location.hash)}
        replace
      />
    );
  if (me.error)
    return (
      <GateError
        text="Couldn’t reach Helix Foundry. Try again in a moment."
        retry={() => void me.refetch()}
      />
    );
  return <SignedIn me={me.data} />;
}

// One retry, and none for a request the WFE refused (4xx).
const client = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 5000,
      retry: (count, e) =>
        count < 1 && !(e instanceof ApiError && e.status < 500),
    },
  },
});

const never = () => () => {};
/** The app, for the page at `path` (the URL's, which the server renders). */
export default function FoundryApp({ path }: { path: string }) {
  // The server's render, and the browser's first, which must match it.
  if (
    !useSyncExternalStore(
      never,
      () => true,
      () => false,
    )
  )
    return <Opening path={path} first />;
  return <Started />;
}

function Started() {
  // Once, ahead of what this renders.
  useState(start);
  return (
    <StrictMode>
      <QueryClientProvider client={client}>
        <BrowserRouter>
          {/* Notifications, for every page (kit/Toaster.tsx). */}
          <Toaster>
            <Routes>
              <Route
                path="/login"
                element={
                  LOCAL ? (
                    <Navigate to="/" replace />
                  ) : TEAM ? (
                    <TeamSignInPage />
                  ) : (
                    <SignInPage />
                  )
                }
              />
              {/* A team build signs in with its company's identity provider
                only: no email codes, accounts or passwords of its own. */}
              <Route
                path="/login/verify"
                element={
                  SELF_HOSTED ? (
                    <Navigate to={LOCAL ? "/" : "/login"} replace />
                  ) : (
                    <VerifyEmailPage />
                  )
                }
              />
              {/* An emailed invitation sent from Foundry (./invited.tsx). */}
              <Route
                path="/login/invited"
                element={
                  SELF_HOSTED ? (
                    <Navigate to={LOCAL ? "/" : "/login"} replace />
                  ) : (
                    <InvitedPage />
                  )
                }
              />
              <Route
                path="/login/sign-up"
                element={
                  SELF_HOSTED ? (
                    <Navigate to={LOCAL ? "/" : "/login"} replace />
                  ) : (
                    <SignUpPage />
                  )
                }
              />
              <Route
                path="/login/forgot"
                element={
                  SELF_HOSTED ? (
                    <Navigate to={LOCAL ? "/" : "/login"} replace />
                  ) : (
                    <ForgotPasswordPage />
                  )
                }
              />
              <Route
                path="/login/reset"
                element={
                  SELF_HOSTED ? (
                    <Navigate to={LOCAL ? "/" : "/login"} replace />
                  ) : (
                    <ResetPasswordPage />
                  )
                }
              />
              <Route path="*" element={<Authenticated />} />
            </Routes>
          </Toaster>
        </BrowserRouter>
      </QueryClientProvider>
    </StrictMode>
  );
}
