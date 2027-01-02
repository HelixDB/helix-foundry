import type { QueryClient } from "@tanstack/react-query";
import type {
  FinishFoundryGmailRequest,
  FoundryGmail,
  FoundryGmailResponse,
  StartFoundryGmailRequest,
  StartFoundryGmailResponse,
} from "../../../shared/wfe";
import { parseReturnPath } from "../../../shared/return-path";
import { trackBeforeLeaving, trackEvent } from "../../analytics";
import { api, ApiError, errorText } from "../../api";
import { forgetEdits } from "../agent/gmail-draft-edits";
import { SLACK_RETURN_TTL_MS } from "../workspace/slack-return";

// Connectors › Gmail's WFE calls and words (hosted): each person's own
// sign-in to Google, which lets Founder read their mail live, for them alone.
// Every call is about the caller: none names a user, and the address comes
// back only to them. It goes into no request, title, label or event.

const path = (ws: string) =>
  `/v1/workspaces/${encodeURIComponent(ws)}/foundry/gmail`;

/** Why Founder isn't reading Gmail in the workspace, or that it may. */
export type GmailOffer = "offered" | "off" | "own_ai_provider";
/**
 * The caller's Gmail as the page shows it: no sign-in, or one Google still
 * honours (`live`) or ended. One kept while the workspace doesn't offer
 * Gmail shows, to be removed. `sendOffered`: Founder drafts emails here, which
 * only their person sends; `sends`: Google lets Foundry do that for them.
 */
export type GmailView = { offer: GmailOffer; sendOffered: boolean } & (
  | { kind: "none" }
  | {
      kind: "kept";
      live: boolean;
      sends: boolean;
      address: string;
      connectedAt: string;
    }
);

/**
 * The view from the WFE's answer; anything it doesn't say reads as off, with
 * no sign-in.
 *
 * @example
 * gmailView({ availability: "FOUNDRY_GMAIL_AVAILABILITY_OFFERED" }); // { offer: "offered", sendOffered: false, kind: "none" }
 * gmailView(undefined); // { offer: "off", sendOffered: false, kind: "none" }
 */
export function gmailView(g: FoundryGmail | undefined): GmailView {
  const offer: GmailOffer =
    g?.availability === "FOUNDRY_GMAIL_AVAILABILITY_OFFERED"
      ? "offered"
      : g?.availability === "FOUNDRY_GMAIL_AVAILABILITY_OWN_AI_PROVIDER"
        ? "own_ai_provider"
        : "off";
  const live = g?.state === "FOUNDRY_GMAIL_STATE_CONNECTED",
    sendOffered = !!g?.sendOffered;
  return live || g?.state === "FOUNDRY_GMAIL_STATE_NEEDS_SIGN_IN"
    ? {
        offer,
        sendOffered,
        kind: "kept",
        live,
        sends: !!g.sends,
        address: g.address || "",
        connectedAt: g.connectedAt || "",
      }
    : { offer, sendOffered, kind: "none" };
}

/** Whether the Connectors panel lists Gmail: offered (or refused for a reason the page explains), or a sign-in to remove. */
export const showsGmail = (view: GmailView | undefined): boolean =>
  !!view && (view.offer !== "off" || view.kind === "kept");

/**
 * The caller's Gmail. A route refused (403) or missing (404, 501: a WFE
 * without it) reads as off. Any other failure is thrown, so one bad answer
 * leaves what was read before, rather than saying that Gmail isn't offered.
 */
export const gmailQuery = (ws: string) => ({
  queryKey: [ws, "gmail"],
  queryFn: async (): Promise<GmailView> => {
    try {
      return gmailView((await api<FoundryGmailResponse>(path(ws))).gmail);
    } catch (e) {
      if (e instanceof ApiError && [403, 404, 501].includes(e.status))
        return gmailView(undefined);
      throw e;
    }
  },
});

/** Where a sign-in goes back to in place of Connectors › Gmail: the page of an email Founder drafted. */
export type GmailBack = { path: string; draftId: string };
/** What the page a sign-in went back to is told (its router state): whether Google lets Foundry send. */
export type GmailBackState = { gmailDraft: { id: string; sends: boolean } };

/** Where Start keeps the workspace a sign-in is for, in this tab. */
const CONNECT_KEY = "foundry.gmail.connect.v1";
/** Workspace ids, as the WFE and the mock make them. */
const WORKSPACE_ID = /^[A-Za-z0-9_-]{1,128}$/;

/**
 * The workspace this tab started a Gmail sign-in for, and where to go back
 * to, while it is fresh (a state lives ten minutes): /gmail/connected
 * finishes it there, since Google's return names no workspace. Null for none,
 * an old one, or one this build can't read; a way back that isn't a path of
 * this site is left out.
 *
 * @example
 * gmailConnect(sessionStorage); // { workspaceId: "ws_acme" }
 */
export function gmailConnect(
  storage: Storage | null,
  now = Date.now(),
): { workspaceId: string; back?: GmailBack } | null {
  try {
    const kept: unknown = JSON.parse(storage?.getItem(CONNECT_KEY) || "null");
    if (!kept || typeof kept !== "object") return null;
    const { workspaceId, at, back } = kept as Record<string, unknown>;
    if (
      typeof workspaceId !== "string" ||
      !WORKSPACE_ID.test(workspaceId) ||
      typeof at !== "number" ||
      at > now ||
      now - at > SLACK_RETURN_TTL_MS
    )
      return null;
    const { path: to, draftId } = (back ?? {}) as Partial<GmailBack>,
      safe = typeof to === "string" && parseReturnPath(to);
    return {
      workspaceId,
      ...(safe && typeof draftId === "string"
        ? { back: { path: safe, draftId } }
        : {}),
    };
  } catch {
    return null;
  }
}

/** Forgets the sign-in this tab started: finished, refused or abandoned. */
export function clearGmailConnect(storage: Storage | null) {
  try {
    storage?.removeItem(CONNECT_KEY);
  } catch {
    // Storage blocked: nothing was kept.
  }
}

/**
 * Starts the caller's sign-in: Google's page to send the browser to, an
 * http(s) address only, which returns to /gmail/connected. The workspace is
 * kept in `storage` first (without it the sign-in couldn't finish, so it
 * doesn't start), with where to go `back` to, and the event goes before the
 * page leaves. `send` asks Google to let Foundry send their email too.
 */
export async function startGmail(
  ws: string,
  storage: Storage | null,
  { send = false, back }: { send?: boolean; back?: GmailBack } = {},
  now = Date.now(),
): Promise<string> {
  const { authorizeUrl } = await api<StartFoundryGmailResponse>(
    path(ws) + ":start",
    (send ? { send } : {}) satisfies StartFoundryGmailRequest,
  );
  const url = URL.parse(authorizeUrl || "");
  if (!url || !/^https?:$/.test(url.protocol))
    throw new Error("Google’s page didn’t come back. Try again.");
  try {
    if (!storage) throw new Error("no storage");
    storage.setItem(
      CONNECT_KEY,
      JSON.stringify({ workspaceId: ws, at: now, ...(back ? { back } : {}) }),
    );
  } catch {
    throw new Error(
      "This browser blocks what the sign-in keeps in this tab. Allow site data for Foundry, then connect again.",
    );
  }
  await trackBeforeLeaving("gmail_connect_started");
  return url.toString();
}

/** Why a sign-in failed, in a word: what the page says, and for analytics. */
export type GmailFailure =
  | "cancelled"
  | "blocked_by_admin"
  | "scopes"
  | "expired"
  | "refused"
  | "other_account"
  | "own_ai_provider"
  | "unavailable"
  | "error";

const REASONS: Record<string, GmailFailure> = {
  FOUNDRY_GMAIL_CANCELLED: "cancelled",
  FOUNDRY_GMAIL_BLOCKED_BY_ADMIN: "blocked_by_admin",
  FOUNDRY_GMAIL_SCOPES: "scopes",
  FOUNDRY_GMAIL_CONNECT_EXPIRED: "expired",
  FOUNDRY_GMAIL_REFUSED: "refused",
  FOUNDRY_GMAIL_OTHER_ACCOUNT: "other_account",
  FOUNDRY_GMAIL_OWN_AI_PROVIDER: "own_ai_provider",
  FOUNDRY_GMAIL_DISABLED: "unavailable",
  FOUNDRY_AGENT_DISABLED: "unavailable",
};

/**
 * Why a sign-in's start or finish was refused (backend server/api/gmail.go's
 * reasons), in a word.
 *
 * @example
 * gmailFailure(new ApiError("tick it", 400, 9, [{ reason: "FOUNDRY_GMAIL_SCOPES" }])); // "scopes"
 * gmailFailure(new TypeError("Failed to fetch")); // "error"
 */
export function gmailFailure(error: unknown): GmailFailure {
  if (!(error instanceof ApiError)) return "error";
  for (const d of error.details ?? []) {
    const reason = (d as { reason?: unknown } | null)?.reason;
    if (typeof reason === "string" && Object.hasOwn(REASONS, reason))
      return REASONS[reason]!;
  }
  return "error";
}

/**
 * Why Google returned an error in place of a code (backend gmailDeclined's
 * reading of it).
 *
 * @example
 * googleFailure("access_denied"); // "cancelled"
 * googleFailure("admin_policy_enforced"); // "blocked_by_admin"
 */
export const googleFailure = (
  error: string,
): "blocked_by_admin" | "cancelled" | "refused" =>
  error === "admin_policy_enforced" || error === "org_internal"
    ? "blocked_by_admin"
    : error === "access_denied"
      ? "cancelled"
      : "refused";

/** Reports a failed sign-in's reason, once, as the page shows it. */
export const gmailFailed = (reason: GmailFailure) =>
  trackEvent("gmail_connect_failed", { reason });

const AGAIN = "Connect your Gmail again.";
/**
 * What /gmail/connected says of a sign-in that didn't finish, in fixed words:
 * Google's own error is never shown, since anyone can send a link with any
 * text in it.
 */
export const GMAIL_FAILURE_COPY: Record<
  Exclude<GmailFailure, "error">,
  { title: string; text: string }
> = {
  cancelled: {
    title: "Your Gmail wasn’t connected",
    text: "You cancelled it at Google.",
  },
  blocked_by_admin: {
    title: "Your Google admin blocks this",
    text: "They don’t let Helix Foundry read Gmail. Ask them to allow it, then connect again.",
  },
  scopes: {
    title: "Founder can’t read your email yet",
    text: "Google asked whether Founder may read it, and that wasn’t ticked. Connect again and tick it.",
  },
  expired: {
    title: "This sign-in ran out",
    text: `It took over ten minutes, or was finished already. ${AGAIN}`,
  },
  refused: { title: "Google refused the sign-in", text: AGAIN },
  other_account: {
    title: "That’s another Google account",
    text: "Founder reads the one you connected. To use the other, disconnect the first one first.",
  },
  own_ai_provider: {
    title: "Your Gmail wasn’t connected",
    text: "Your workspace uses its own AI provider, which could keep your email.",
  },
  unavailable: {
    title: "Your Gmail wasn’t connected",
    text: "Founder doesn’t read Gmail in this workspace.",
  },
};

/** What the page says of the error a sign-in's finish ended with. */
export function gmailFailureCopy(error: unknown): {
  title: string;
  text: string;
} {
  const reason = gmailFailure(error);
  return reason === "error"
    ? { title: "Your Gmail wasn’t connected", text: errorText(error) }
    : GMAIL_FAILURE_COPY[reason];
}

/**
 * Finishes the caller's sign-in with what Google returned: their Gmail, or
 * the refusal thrown as it came, reported first.
 */
export async function finishGmail(
  ws: string,
  answer: FinishFoundryGmailRequest,
): Promise<GmailView> {
  try {
    const { gmail } = await api<FoundryGmailResponse>(
      path(ws) + ":finish",
      answer,
    );
    trackEvent("gmail_connected");
    return gmailView(gmail);
  } catch (e) {
    gmailFailed(
      "error" in answer ? googleFailure(answer.error) : gmailFailure(e),
    );
    throw e;
  }
}

/**
 * Removes the caller's sign-in and the chats that read mail through it, after
 * which Helix asks Google to revoke it: they are gone whatever Google says.
 * What this tab holds of an email those chats drafted goes too.
 */
export async function disconnectGmail(ws: string): Promise<GmailView> {
  const { gmail } = await api<FoundryGmailResponse>(
    path(ws),
    undefined,
    "DELETE",
  );
  trackEvent("gmail_disconnected");
  forgetEdits({ workspaceId: ws });
  return gmailView(gmail);
}

/**
 * Forgets what this tab read of the caller's chats, once some of them went
 * with a sign-in: a chat's messages and answers are otherwise kept for some
 * minutes after its page closes, and one opened again shows them first. An
 * open chat is read afresh, and says it is gone.
 */
export function forgetChats(qc: QueryClient, ws: string) {
  for (const kept of ["thread", "events", "gmail-draft"])
    void qc.resetQueries({ queryKey: [ws, "agent", kept] });
  void qc.invalidateQueries({ queryKey: [ws, "agent", "threads"] });
}
