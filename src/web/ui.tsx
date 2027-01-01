import "./ui.css";
import { createContext, useContext, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { CircleAlert } from "lucide-react";
import type { ResourceScope } from "../shared/wfe";
import { Button, Spinner, useDelayedFlag } from "./kit";
import { errorText } from "./api";

// The open workspace and the signed-in user, for every page in the shell.
export type WorkspaceRole = "owner" | "admin" | "member";
/** Owners and admins manage the workspace: its ontologies, connectors,
 *  members and billing (workspace.*.manage). Members only read. */
export const canManage = (role: WorkspaceRole) => role !== "member";
export type ShellWorkspace = {
  id: string;
  slug: string;
  name: string;
  role: WorkspaceRole;
  // A member's query access to the workspace's projects (whoami's
  // projectAccess.queryRead; unset reads as none), undefined when it isn't
  // known: owners and admins, or a WFE that doesn't say.
  queryRead?: ResourceScope;
};
export type ShellUser = { id: string; name: string; email: string };

/** The open workspace as every page reads it (useWorkspace). */
export type WorkspaceValue = ShellWorkspace & {
  user: ShellUser;
  // The workspace has no ontology yet: the shell offers nothing but the
  // onboarding (main.tsx's OnboardingRoutes).
  onboarding: boolean;
  // The user reads only through source grants (a member an owner or admin
  // restricted, GET .../foundry/access/me): the shell offers Ask (Founder,
  // read-only, where the build has it), the pinned dashboards and the
  // ontologies those grants cover, read only, and nothing else.
  grantee: boolean;
  // The ontologies whose current loads the user's source grants hold any of:
  // what a grantee, or a member who can't query an ontology's database,
  // reads (../areas/workspace/access-model.ts readAccess).
  granted: readonly string[];
  // Those of them the grants hold only some of (readsPart).
  partial: readonly string[];
  // The user may use the use cases (Usage pages) of the ontologies they read:
  // anyone but a grantee whose Usage permission is off. A grantee sees the runs it
  // started of an ontology in `partial`, and every run of the others.
  workflows: boolean;
  // A toast. `error` marks one that says something went wrong: what failed,
  // where a call did, so a refusal the shell has said already (the plan has
  // ended) isn't said again.
  notify: (text: string, error?: unknown) => void;
};

export const WorkspaceContext = createContext<WorkspaceValue>({
  id: "",
  slug: "",
  name: "",
  role: "member",
  user: { id: "", name: "", email: "" },
  onboarding: false,
  grantee: false,
  granted: [],
  partial: [],
  workflows: true,
  notify: () => {},
});
export const useWorkspace = () => useContext(WorkspaceContext);

/**
 * Runs a change and reports the outcome in a toast: `message` once it's
 * done, else what failed (`failed`, "Couldn’t save the setting") and why, in
 * words (`errorText`). It settles when its own call does: the queries it
 * touched (`keys`, prefixes; the workspace's by default) are read again
 * behind it, not waited for, so the button and the toast answer at once.
 */
export function useAction() {
  const qc = useQueryClient(),
    { id, notify } = useWorkspace(),
    [pending, setPending] = useState(false);
  return {
    pending,
    run: async <T,>(
      fn: () => Promise<T>,
      message?: string,
      failed?: string,
      keys: readonly (readonly unknown[])[] = [[id]],
    ) => {
      setPending(true);
      try {
        const result = await fn();
        for (const queryKey of keys) void qc.invalidateQueries({ queryKey });
        if (message) notify(message);
        return result;
      } catch (e) {
        notify(failed ? `${failed}. ${errorText(e)}` : errorText(e), e);
        return undefined;
      } finally {
        setPending(false);
      }
    },
  };
}

/**
 * A read that failed with nothing to show in its place: "Couldn’t load
 * `what`." and why, in words, then Retry where it can be asked again.
 */
export function LoadFailed({
  what,
  error,
  retry,
}: {
  what: string;
  error: unknown;
  retry?: () => unknown;
}) {
  return (
    <>
      <p role="alert" className="hf-form-error">
        Couldn’t load {what}. {errorText(error)}
      </p>
      {retry && (
        <Button size="sm" onClick={() => void retry()}>
          Retry
        </Button>
      )}
    </>
  );
}

/**
 * A region still loading, its box held from the start: empty for the first
 * 300 ms, so a quick answer shows nothing, then a spinner and "Loading…".
 */
export function Loading() {
  const shown = useDelayedFlag(true);
  return (
    <div className="loading" aria-busy="true">
      {shown && (
        <>
          <Spinner size={22} /> Loading…
        </>
      )}
    </div>
  );
}

/**
 * Under a page whose query failed to refetch: the page keeps what it last
 * loaded (TanStack keeps `data` and sets `error`) and says so, with Retry.
 * Pages show their error state only when there is no data at all.
 */
export function RefreshFailed({
  query,
}: {
  query: { error: Error | null; refetch: () => unknown };
}) {
  if (!query.error) return null;
  return (
    <p role="status" className="hf-refresh-failed">
      <CircleAlert size={14} aria-hidden /> Couldn’t refresh.{" "}
      <Button size="sm" variant="ghost" onClick={() => void query.refetch()}>
        Retry
      </Button>
    </p>
  );
}

/**
 * Whether a key press belongs to an IME composition (a CJK candidate being
 * confirmed), so Enter mustn't send or go on. WebKit ends the composition
 * before the keydown of the Enter that confirms it, so that keydown has
 * isComposing false; its deprecated keyCode 229 is the only sign Safari
 * gives.
 *
 * @example
 * composing({ nativeEvent: { isComposing: false }, keyCode: 229 }); // true
 * composing({ nativeEvent: { isComposing: false }, keyCode: 13 }); // false
 */
export const composing = (e: {
  nativeEvent: { isComposing: boolean };
  keyCode: number;
}) => e.nativeEvent.isComposing || e.keyCode === 229;
