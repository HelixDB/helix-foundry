import type {
  FinishFoundrySlackInstallRequest,
  FoundrySlack,
  FoundrySlackAccessRequest,
  FoundrySlackInstall,
  FoundrySlackLink,
  FoundrySlackLinkRefusal,
  FoundrySlackLinkResponse,
  FoundrySlackResponse,
  FoundrySlackConversationType,
  FoundrySlackUserSearch,
  FoundrySlackUserSearchResponse,
  FinishFoundrySlackUserSearchRequest,
  ListFoundrySlackLinksResponse,
  UpdateFoundrySlackRequest,
  PreviewFoundrySlackLinkResponse,
  StartFoundrySlackInstallRequest,
  StartFoundrySlackInstallResponse,
  StartFoundrySlackUserSearchResponse,
} from "../../../shared/wfe";
import { trackBeforeLeaving, trackEvent } from "../../analytics";
import { api, ApiError } from "../../api";
import { SLACK_RETURN_TTL_MS } from "./slack-return";

// Connectors › Slack's WFE calls and words: Helix's own Slack app, Helix
// Foundry, which answers people in one Slack workspace as Founder, each
// linked Slack user as their own Foundry user. Owners and admins add it by
// Slack's OAuth and disconnect it; each person links their own Slack
// account from the one-time link the app sends them, and, where Helix
// offers it, signs in to Slack for Founder's live search of their Slack
// (hosted only). A local install does the rest through Helix's relay
// (./relay-api.ts).

const path = (ws: string) =>
  `/v1/workspaces/${encodeURIComponent(ws)}/foundry/slack`;

/** What the page says about answers in Slack, wherever it shows the app. */
export const SLACK_NOTICE =
  "Answers in a channel are visible to everyone in it, guests included; ask in a DM for private answers. Helix Foundry doesn’t answer in channels shared with other organisations. AI answers can be wrong; check the cited sources.";

/** The reasons the Slack routes refuse with (backend server/api/slack.go). */
export const SLACK_REASONS = [
  "FOUNDRY_SLACK_DISABLED",
  "FOUNDRY_SLACK_NOT_OFFERED",
  "FOUNDRY_SLACK_INSTALLED",
  "FOUNDRY_AGENT_DISABLED",
  "FOUNDRY_SLACK_INSTALL_EXPIRED",
  "FOUNDRY_SLACK_CANCELLED",
  "FOUNDRY_SLACK_INSTALL_FAILED",
  "FOUNDRY_SLACK_REFUSED",
  "FOUNDRY_SLACK_ENTERPRISE_INSTALL",
  "FOUNDRY_SLACK_SCOPES",
  "FOUNDRY_SLACK_TEAM_TAKEN",
  "FOUNDRY_SLACK_DISCONNECTING",
  "FOUNDRY_SLACK_LINK_EXPIRED",
  "FOUNDRY_SLACK_LINK_REFUSED",
  "FOUNDRY_SLACK_BOT_HOSTED_ONLY",
  // A member's own Slack sign-in for Founder's search.
  "FOUNDRY_SLACK_USER_SEARCH_DISABLED",
  "FOUNDRY_SLACK_APP_NOT_INSTALLED",
  "FOUNDRY_SLACK_CONNECT_EXPIRED",
  "FOUNDRY_SLACK_CONNECT_TEAM",
  "FOUNDRY_SLACK_CONNECT_NOT_A_MEMBER",
  "FOUNDRY_SLACK_USER_TAKEN",
  "FOUNDRY_SLACK_LINKED_ELSEWHERE",
  // A local install's Slack, through Helix's relay.
  "FOUNDRY_SLACK_LOCAL_ONLY",
  "FOUNDRY_SLACK_OWNER_LINK",
  "FOUNDRY_RELAY_DISABLED",
  "FOUNDRY_RELAY_LOCAL_ONLY",
  "FOUNDRY_RELAY_LINK_EXPIRED",
  "FOUNDRY_RELAY_NOT_LINKED",
  "FOUNDRY_RELAY_LINK_REVOKED",
] as const;
export type SlackReason = (typeof SLACK_REASONS)[number];

const errorInfo = (error: unknown) =>
  error instanceof ApiError
    ? (error.details || []).flatMap((d) => {
        if (!d || typeof d !== "object") return [];
        const { reason, metadata } = d as {
          reason?: unknown;
          metadata?: unknown;
        };
        const known = SLACK_REASONS.find((r) => r === reason);
        return known
          ? [
              {
                reason: known,
                metadata: (metadata && typeof metadata === "object"
                  ? metadata
                  : {}) as Record<string, unknown>,
              },
            ]
          : [];
      })[0]
    : undefined;

/**
 * The Slack reason a call was refused with (its ErrorInfo), if it gave one.
 *
 * @example
 * slackReason(new ApiError("taken", 400, 9, [{ reason: "FOUNDRY_SLACK_TEAM_TAKEN" }])); // "FOUNDRY_SLACK_TEAM_TAKEN"
 * slackReason(new Error("offline")); // undefined
 */
export const slackReason = (error: unknown): SlackReason | undefined =>
  errorInfo(error)?.reason;

/**
 * What the shared bot reads: everything in the workspace an unrestricted
 * member reads (a new bot's), or only the sources Settings › Access gives
 * its key.
 */
export type SlackBotScope = "workspace" | "sources";

/**
 * Whom an install's bot acts as: each linked Slack user as themselves, or
 * one shared bot, a workspace key no one holds (its `credentialId`; null
 * when the WFE didn't say), reading what its `scope` says. `broken`: the key
 * was revoked, deleted, expired or given database permissions, so the bot
 * can't answer until bot mode is turned off and on.
 */
export type SlackMode =
  | { kind: "per_person" }
  | {
      kind: "bot";
      credentialId: string | null;
      credentialName: string;
      broken: boolean;
      scope: SlackBotScope;
    };

/**
 * An install's mode as the WFE says it: BOT is the shared bot, anything
 * else (PER_PERSON, unset from a WFE before bot mode) per person. A bot
 * reads its sources only when the WFE says SOURCES, else the workspace,
 * every bot's default.
 *
 * @example
 * slackMode({ identityMode: "FOUNDRY_SLACK_IDENTITY_MODE_BOT", bot: { credentialId: "sc_1", credentialName: "Slack bot (Acme)" } });
 * // { kind: "bot", credentialId: "sc_1", credentialName: "Slack bot (Acme)", broken: false, scope: "workspace" }
 * slackMode({ identityMode: "FOUNDRY_SLACK_IDENTITY_MODE_BOT", bot: { scope: "FOUNDRY_SLACK_BOT_SCOPE_SOURCES" } }).scope; // "sources"
 * slackMode({}); // { kind: "per_person" }
 */
export function slackMode(install: FoundrySlackInstall): SlackMode {
  if (install.identityMode !== "FOUNDRY_SLACK_IDENTITY_MODE_BOT")
    return { kind: "per_person" };
  const bot = install.bot || {};
  return {
    kind: "bot",
    credentialId: bot.credentialId || null,
    credentialName: bot.credentialName || "",
    broken: !!bot.broken,
    scope:
      bot.scope === "FOUNDRY_SLACK_BOT_SCOPE_SOURCES" ? "sources" : "workspace",
  };
}

/** Connectors › Slack's state: what the workspace has and what the caller may do. */
export type SlackView =
  // Helix Foundry for Slack is off where this site's API runs.
  | { kind: "unavailable" }
  // Helix doesn't offer it to this workspace yet (its install list).
  | { kind: "not_offered"; canManage: boolean }
  | { kind: "not_installed"; canManage: boolean }
  | {
      kind: "installed";
      canManage: boolean;
      install: FoundrySlackInstall;
      mode: SlackMode;
      myLink: FoundrySlackLink | null;
    };

/**
 * The page's state from GET .../foundry/slack's answer: an install shows
 * whether or not the workspace is still on the install list (it stays until
 * disconnected).
 *
 * @example
 * slackView({ installAllowed: true, canManage: true }); // { kind: "not_installed", canManage: true }
 * slackView({ installAllowed: false }); // { kind: "not_offered", canManage: false }
 */
export function slackView(s: FoundrySlack | undefined): SlackView {
  const canManage = !!s?.canManage;
  if (s?.install)
    return {
      kind: "installed",
      canManage,
      install: s.install,
      mode: slackMode(s.install),
      myLink: s.myLink || null,
    };
  return {
    kind: s?.installAllowed ? "not_installed" : "not_offered",
    canManage,
  };
}

export const slackKey = (ws: string) => [ws, "foundry-slack"];
/** The workspace's Slack; FOUNDRY_SLACK_DISABLED reads as unavailable. */
export const slackQuery = (ws: string) => ({
  queryKey: slackKey(ws),
  queryFn: async (): Promise<SlackView> => {
    try {
      return slackView((await api<FoundrySlackResponse>(path(ws))).slack);
    } catch (e) {
      if (slackReason(e) === "FOUNDRY_SLACK_DISABLED")
        return { kind: "unavailable" };
      throw e;
    }
  },
});

/**
 * Who is linked, oldest first, and, on a local install, the Slack users who
 * asked to use it, oldest first: owners and admins only.
 */
export const slackLinksQuery = (ws: string) => ({
  queryKey: [...slackKey(ws), "links"],
  queryFn: async (): Promise<{
    links: FoundrySlackLink[];
    requests: FoundrySlackAccessRequest[];
  }> => {
    const r = await api<ListFoundrySlackLinksResponse>(path(ws) + "/links");
    return { links: r.links || [], requests: r.requests || [] };
  },
});

/**
 * The page an install returns to once finished, from the return path the
 * WFE allows (its contract keeps the site's old addresses): Founder in
 * Slack for /settings/slack or none, the Slack form's page for
 * /data?add=slack, or a connection's page; null for anything else, which
 * could send the person elsewhere.
 *
 * @example
 * slackReturnTo("/data?add=slack"); // "/data/new/slack"
 * slackReturnTo("/data/connections/conn_1"); // "/data/connections/conn_1"
 * slackReturnTo(""); // "/data/slack"
 * slackReturnTo("https://evil.example/"); // null
 */
export function slackReturnTo(path: string | undefined): string | null {
  if (!path || path === "/settings/slack") return "/data/slack";
  if (path === "/data?add=slack") return "/data/new/slack";
  // The WFE's ids are letters and digits; the mock's have an underscore.
  return /^\/data\/connections\/[0-9A-Za-z_]{1,64}$/.test(path) ? path : null;
}

/**
 * Starts adding the app, or adding it again for the permissions it lacks:
 * Slack's page to send the browser to, an http(s) address only, coming
 * back to `returnPath` once finished (Connectors › Slack by default). The
 * event goes before the page leaves.
 */
export async function startSlackInstall(
  ws: string,
  returnPath?: string,
): Promise<string> {
  const { authorizeUrl } = await api<StartFoundrySlackInstallResponse>(
    path(ws) + ":start-install",
    (returnPath
      ? { returnPath }
      : {}) satisfies StartFoundrySlackInstallRequest,
  );
  let url: URL;
  try {
    url = new URL(authorizeUrl || "");
  } catch {
    throw new Error("Slack’s page didn’t come back. Try again.");
  }
  if (url.protocol !== "https:" && url.protocol !== "http:")
    throw new Error("Slack’s page didn’t come back. Try again.");
  await trackBeforeLeaving("slack_install_started");
  return url.toString();
}

/** Why adding the app failed, in a word for analytics. */
export type SlackInstallFailure =
  | "cancelled"
  | "expired"
  | "refused"
  | "enterprise"
  | "scopes"
  | "team_taken"
  | "disconnecting"
  | "installed"
  | "not_offered"
  | "agent_disabled"
  | "unavailable"
  | "error";

/**
 * Why a finish (or a start) was refused, in a word.
 *
 * @example
 * installFailure(new ApiError("taken", 400, 9, [{ reason: "FOUNDRY_SLACK_TEAM_TAKEN" }])); // "team_taken"
 * installFailure(new TypeError("Failed to fetch")); // "error"
 */
export function installFailure(error: unknown): SlackInstallFailure {
  switch (slackReason(error)) {
    case "FOUNDRY_SLACK_INSTALL_EXPIRED":
      return "expired";
    case "FOUNDRY_SLACK_CANCELLED":
      return "cancelled";
    case "FOUNDRY_SLACK_REFUSED":
      return "refused";
    case "FOUNDRY_SLACK_ENTERPRISE_INSTALL":
      return "enterprise";
    case "FOUNDRY_SLACK_SCOPES":
      return "scopes";
    case "FOUNDRY_SLACK_TEAM_TAKEN":
      return "team_taken";
    case "FOUNDRY_SLACK_DISCONNECTING":
      return "disconnecting";
    case "FOUNDRY_SLACK_INSTALLED":
      return "installed";
    case "FOUNDRY_SLACK_NOT_OFFERED":
      return "not_offered";
    case "FOUNDRY_AGENT_DISABLED":
      return "agent_disabled";
    case "FOUNDRY_SLACK_DISABLED":
      return "unavailable";
    default:
      return "error";
  }
}

/**
 * What Slack's return said when it carried no code: the person cancelled
 * (access_denied), or Slack refused.
 *
 * @example
 * slackReturnFailure("access_denied"); // "cancelled"
 */
export const slackReturnFailure = (error: string): SlackInstallFailure =>
  error === "access_denied" ? "cancelled" : "refused";

/**
 * What /slack/installed says of a return that carried no code, in words of
 * its own: Slack's `error` is never shown, since anyone can send a link
 * with any text in it.
 *
 * @example
 * slackReturnCopy("access_denied").title; // "Helix Foundry wasn’t added"
 * slackReturnCopy("invalid_scope").text; // "Slack didn’t add Helix Foundry. Add it again from Connectors › Slack."
 */
export const slackReturnCopy = (
  error: string,
): { title: string; text: string } =>
  slackReturnFailure(error) === "cancelled"
    ? {
        title: "Helix Foundry wasn’t added",
        text: "Adding it to Slack was cancelled. Add it again from Connectors › Slack whenever you’re ready.",
      }
    : {
        title: "Slack didn’t add Helix Foundry",
        text: "Slack didn’t add Helix Foundry. Add it again from Connectors › Slack.",
      };

/** Reports a failed install's reason, once, as the page shows it. */
export const installFailed = (reason: SlackInstallFailure) =>
  trackEvent("slack_install_failed", { reason });

/**
 * The origin of a local install's Connectors › Slack on this computer, as
 * Helix accepts it (backend model.ParseRelayRedirect):
 * http://localhost[:port]/settings/slack or http://127.0.0.1[:port]/...,
 * nothing else in it; null for anything else. Helix sends the browser back there from linking the install
 * (./relay-api.ts) and from adding the app for it.
 *
 * @example
 * relayRedirect("http://localhost:3000/settings/slack"); // "http://localhost:3000"
 * relayRedirect("http://localhost.evil.example/settings/slack"); // null
 */
export function relayRedirect(uri: string | undefined): string | null {
  const m =
    /^http:\/\/(localhost|127\.0\.0\.1)(?::([1-9][0-9]{0,4}))?\/settings\/slack$/.exec(
      uri || "",
    );
  if (!m || Number(m[2] ?? 1) > 65535) return null;
  return uri!.slice(0, -"/settings/slack".length);
}

/**
 * Where a refused finish sends the browser back to: the Connectors › Slack of
 * the linked local install that started the install (the WFE's ErrorInfo
 * metadata `return_to`, as relayRedirect accepts it, whatever the reason),
 * or null for an install of this Helix workspace, or none known.
 *
 * @example
 * installReturnTo(new ApiError("cancelled", 400, 9, [{ reason: "FOUNDRY_SLACK_CANCELLED", metadata: { return_to: "http://localhost:3000/settings/slack" } }])); // "http://localhost:3000/settings/slack"
 * installReturnTo(new ApiError("x", 400, 9, [{ metadata: { return_to: "https://evil.example/settings/slack" } }])); // null
 */
export function installReturnTo(error: unknown): string | null {
  if (!(error instanceof ApiError)) return null;
  for (const d of error.details || []) {
    const metadata =
      d && typeof d === "object"
        ? (d as { metadata?: unknown }).metadata
        : undefined;
    const to =
      metadata && typeof metadata === "object"
        ? (metadata as Record<string, unknown>).return_to
        : undefined;
    if (typeof to === "string" && relayRedirect(to)) return to;
  }
  return null;
}

/**
 * Tells the WFE the person cancelled on Slack's page (`error`, Slack's
 * code, with the install's `state`), which spends the state: the Settings ›
 * Slack of the linked local install that started it, to send the browser
 * back to, or null for an install of this Helix workspace, or when the WFE
 * didn't say (the cancel is reported by the page, not here).
 */
export async function cancelSlackInstall(
  error: string,
  state: string,
): Promise<string | null> {
  try {
    await api<FoundrySlackResponse>("/v1/foundry/slack:finish-install", {
      error,
      state,
    } satisfies FinishFoundrySlackInstallRequest);
    return null;
  } catch (e) {
    return installReturnTo(e);
  }
}

/**
 * Finishes adding the app with what Slack returned: the workspace's Slack
 * after it, which names the workspace the state was for, where the install
 * was started from (slackReturnTo), and, for one a linked local install
 * started, that install's own Connectors › Slack (relayRedirect) to send
 * the browser to instead. A refusal is thrown as it came; installReturnTo
 * reads where it sends a local install's owner back to.
 */
export async function finishSlackInstall(
  code: string,
  state: string,
): Promise<{
  slack: FoundrySlack;
  returnPath: string;
  returnTo: string | null;
}> {
  try {
    const { slack, returnPath, returnTo } = await api<FoundrySlackResponse>(
      "/v1/foundry/slack:finish-install",
      { code, state },
    );
    trackEvent("slack_installed");
    return {
      slack: slack || {},
      returnPath: slackReturnTo(returnPath) || "/data/slack",
      returnTo: relayRedirect(returnTo) ? returnTo! : null,
    };
  } catch (e) {
    installFailed(installFailure(e));
    throw e;
  }
}

/** Disconnects the workspace's install: owners and admins. */
export async function disconnectSlack(ws: string): Promise<SlackView> {
  const { slack } = await api<FoundrySlackResponse>(
    path(ws) + ":disconnect",
    {},
  );
  trackEvent("slack_disconnected");
  return slackView(slack);
}

/**
 * Sets whom the install acts as, for owners and admins: "bot" makes the
 * shared bot's key, "per_person" revokes it and deletes the bot's threads.
 * The mode it has already changes nothing.
 */
export async function updateSlackMode(
  ws: string,
  mode: SlackMode["kind"],
): Promise<SlackView> {
  const { slack } = await api<FoundrySlackResponse>(
    path(ws),
    {
      identityMode:
        mode === "bot"
          ? "FOUNDRY_SLACK_IDENTITY_MODE_BOT"
          : "FOUNDRY_SLACK_IDENTITY_MODE_PER_PERSON",
    } satisfies UpdateFoundrySlackRequest,
    "PATCH",
  );
  trackEvent("slack_mode_changed", { mode });
  return slackView(slack);
}

/**
 * Sets what the shared bot reads, for owners and admins: the whole
 * workspace, or only the sources Settings › Access gives its key. The scope
 * it has already changes nothing.
 */
export async function updateSlackBotScope(
  ws: string,
  scope: SlackBotScope,
): Promise<SlackView> {
  const { slack } = await api<FoundrySlackResponse>(
    path(ws),
    {
      identityMode: "FOUNDRY_SLACK_IDENTITY_MODE_BOT",
      botScope:
        scope === "workspace"
          ? "FOUNDRY_SLACK_BOT_SCOPE_WORKSPACE"
          : "FOUNDRY_SLACK_BOT_SCOPE_SOURCES",
    } satisfies UpdateFoundrySlackRequest,
    "PATCH",
  );
  trackEvent("slack_bot_scope_changed", { scope });
  return slackView(slack);
}

/** Why a person couldn't link their Slack account, in a word for analytics. */
export type SlackLinkFailure =
  | "email_mismatch"
  | "email_unconfirmed"
  | "not_a_member"
  | "expired"
  | "error";

const refusalFailure: Record<
  Exclude<FoundrySlackLinkRefusal, "FOUNDRY_SLACK_LINK_REFUSAL_UNSPECIFIED">,
  SlackLinkFailure
> = {
  FOUNDRY_SLACK_LINK_REFUSAL_EMAIL_MISMATCH: "email_mismatch",
  FOUNDRY_SLACK_LINK_REFUSAL_EMAIL_UNCONFIRMED: "email_unconfirmed",
  FOUNDRY_SLACK_LINK_REFUSAL_NOT_A_MEMBER: "not_a_member",
};

/**
 * A refusal's word, or undefined for none (UNSPECIFIED, unset, or one this
 * build doesn't know).
 *
 * @example
 * refusalOfLink("FOUNDRY_SLACK_LINK_REFUSAL_NOT_A_MEMBER"); // "not_a_member"
 * refusalOfLink("FOUNDRY_SLACK_LINK_REFUSAL_UNSPECIFIED"); // undefined
 */
export const refusalOfLink = (
  refusal: string | undefined,
): SlackLinkFailure | undefined =>
  Object.hasOwn(refusalFailure, refusal || "")
    ? refusalFailure[refusal as keyof typeof refusalFailure]
    : undefined;

/**
 * Why a link call failed, in a word: a refusal (its metadata names which),
 * an expired or spent token, or anything else.
 *
 * @example
 * linkFailure(new ApiError("used", 400, 9, [{ reason: "FOUNDRY_SLACK_LINK_EXPIRED" }])); // "expired"
 */
export function linkFailure(error: unknown): SlackLinkFailure {
  const info = errorInfo(error);
  if (info?.reason === "FOUNDRY_SLACK_LINK_EXPIRED") return "expired";
  if (info?.reason === "FOUNDRY_SLACK_LINK_REFUSED")
    return (
      refusalOfLink(
        typeof info.metadata.refusal === "string"
          ? info.metadata.refusal
          : undefined,
      ) || "error"
    );
  return "error";
}

/**
 * What linking the token's Slack user to the caller would do. A refusal, or
 * a token that has expired, is reported as the page shows it.
 */
export async function previewSlackLink(
  ws: string,
  token: string,
): Promise<PreviewFoundrySlackLinkResponse> {
  try {
    const preview = await api<PreviewFoundrySlackLinkResponse>(
      path(ws) + "/links:preview",
      { token },
    );
    const refused = preview.matchesYou
      ? undefined
      : refusalOfLink(preview.refusal) || "error";
    if (refused) trackEvent("slack_link_refused", { reason: refused });
    return preview;
  } catch (e) {
    const reason = linkFailure(e);
    if (reason === "expired") trackEvent("slack_link_refused", { reason });
    throw e;
  }
}

/** Links the token's Slack user to the caller, spending the token. */
export async function createSlackLink(
  ws: string,
  token: string,
): Promise<FoundrySlackLink> {
  try {
    const { link } = await api<FoundrySlackLinkResponse>(path(ws) + "/links", {
      token,
    });
    trackEvent("slack_linked");
    return link || {};
  } catch (e) {
    trackEvent("slack_link_refused", { reason: linkFailure(e) });
    throw e;
  }
}

/** Unlinks a Slack user: the caller's own, or, for owners and admins, anyone's. */
export const deleteSlackLink = (ws: string, slackUserId: string) =>
  api<void>(
    path(ws) + "/links/" + encodeURIComponent(slackUserId),
    undefined,
    "DELETE",
  );

/**
 * Why a preview says the Slack user can't be linked to the caller, in
 * words; null when they can be.
 *
 * @example
 * linkRefusalText({ matchesYou: true }); // null
 * linkRefusalText({ matchesYou: false, refusal: "FOUNDRY_SLACK_LINK_REFUSAL_EMAIL_UNCONFIRMED" }); // "Slack hasn’t confirmed this Slack account’s email. Confirm it in Slack, then open the link again."
 */
export function linkRefusalText(
  preview: PreviewFoundrySlackLinkResponse,
): string | null {
  if (preview.matchesYou) return null;
  switch (refusalOfLink(preview.refusal)) {
    case "email_unconfirmed":
      return "Slack hasn’t confirmed this Slack account’s email. Confirm it in Slack, then open the link again.";
    case "not_a_member":
      return "This Slack account isn’t a full member of the connected Slack workspace. Guests and people of other organisations can’t use Helix Foundry.";
    case "email_mismatch":
    default:
      return "This Slack account’s email isn’t your Foundry email. Sign in to Foundry as the person the Slack account is.";
  }
}

// ---------------------------------------------------------------- search

/** A kind of Slack conversation a member's sign-in lets Founder search. */
export type SlackConversation = "public" | "private" | "group" | "direct";

const CONVERSATIONS: Record<
  Exclude<
    FoundrySlackConversationType,
    "FOUNDRY_SLACK_CONVERSATION_TYPE_UNSPECIFIED"
  >,
  SlackConversation
> = {
  FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL: "public",
  FOUNDRY_SLACK_CONVERSATION_TYPE_PRIVATE_CHANNEL: "private",
  FOUNDRY_SLACK_CONVERSATION_TYPE_GROUP_DM: "group",
  FOUNDRY_SLACK_CONVERSATION_TYPE_DIRECT_MESSAGE: "direct",
};

/** Each kind of conversation as the page says it, in Slack's order. */
export const CONVERSATION_WORDS: Record<SlackConversation, string> = {
  public: "public channels",
  private: "private channels you’re in",
  group: "group messages",
  direct: "direct messages",
};

/**
 * The caller's own Slack sign-in for Founder's search, as Founder in Slack
 * shows it: not offered and not signed in (the panel hides), offered
 * (Connect your Slack), or signed in, whether or not it is still offered
 * (a sign-in kept while the flag is off shows, to be removed).
 */
export type SlackSearchView =
  | { kind: "unavailable" }
  | { kind: "available" }
  | {
      kind: "connected";
      available: boolean;
      slackUserId: string;
      slackName: string;
      conversations: SlackConversation[];
      connectedAt: string;
    };

/**
 * The view from the WFE's answer: the kinds of conversation it names that
 * this build knows, each once, in Slack's order.
 *
 * @example
 * slackSearchView({ available: true }); // { kind: "available" }
 * slackSearchView({ connected: true, slackUserId: "U0ADA", conversationTypes: ["FOUNDRY_SLACK_CONVERSATION_TYPE_DIRECT_MESSAGE", "FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL"] }).conversations; // ["public", "direct"]
 * slackSearchView(undefined); // { kind: "unavailable" }
 */
export function slackSearchView(
  s: FoundrySlackUserSearch | undefined,
): SlackSearchView {
  if (!s?.connected)
    return { kind: s?.available ? "available" : "unavailable" };
  const granted = new Set(
    (s.conversationTypes || []).flatMap((t) =>
      Object.hasOwn(CONVERSATIONS, t)
        ? [CONVERSATIONS[t as keyof typeof CONVERSATIONS]]
        : [],
    ),
  );
  return {
    kind: "connected",
    available: !!s.available,
    slackUserId: s.slackUserId || "",
    slackName: s.slackName || "",
    conversations: (
      Object.keys(CONVERSATION_WORDS) as SlackConversation[]
    ).filter((c) => granted.has(c)),
    connectedAt: s.connectedAt || "",
  };
}

const searchPath = (ws: string) => path(ws) + "/user-search";

/**
 * The caller's sign-in, under the workspace's Slack key, so what changes
 * the Slack (a link removed, the app disconnected) reads it again. A
 * refusal of the route (foundry.slack off, or a WFE without it) reads as
 * unavailable, and the panel hides; a session that ended still signs out.
 */
export const slackSearchQuery = (ws: string) => ({
  queryKey: [...slackKey(ws), "user-search"],
  queryFn: async (): Promise<SlackSearchView> => {
    try {
      return slackSearchView(
        (await api<FoundrySlackUserSearchResponse>(searchPath(ws))).search,
      );
    } catch (e) {
      if (e instanceof ApiError && e.status !== 401)
        return { kind: "unavailable" };
      throw e;
    }
  },
});

/** Where Start keeps the workspace a sign-in is for, in this tab. */
const CONNECT_KEY = "foundry.slack.connect.v1";
/** Workspace ids, as the WFE and the mock make them. */
const WORKSPACE_ID = /^[A-Za-z0-9_-]{1,128}$/;

/**
 * The workspace this tab started a Slack sign-in for, while it is fresh
 * (a state lives ten minutes): /slack/connected finishes it there, since
 * Slack's return names no workspace. Null for none, an old one, or one
 * this build can't read.
 *
 * @example
 * slackConnectWorkspace(sessionStorage); // "ws_acme"
 */
export function slackConnectWorkspace(
  storage: Storage | null,
  now = Date.now(),
): string | null {
  try {
    const kept: unknown = JSON.parse(storage?.getItem(CONNECT_KEY) || "null");
    if (!kept || typeof kept !== "object") return null;
    const { workspaceId, at } = kept as Record<string, unknown>;
    return typeof workspaceId === "string" &&
      WORKSPACE_ID.test(workspaceId) &&
      typeof at === "number" &&
      at <= now &&
      now - at <= SLACK_RETURN_TTL_MS
      ? workspaceId
      : null;
  } catch {
    return null;
  }
}

/** Forgets the sign-in this tab started: finished, refused or abandoned. */
export function clearSlackConnect(storage: Storage | null) {
  try {
    storage?.removeItem(CONNECT_KEY);
  } catch {
    // Storage blocked: nothing was kept.
  }
}

/**
 * Starts the caller's Slack sign-in for Founder's search: Slack's page to
 * send the browser to, an http(s) address only, which returns to
 * /slack/connected. The workspace is kept in `storage` first (without it
 * the sign-in couldn't finish, so it doesn't start), and the event goes
 * before the page leaves.
 */
export async function startSlackSearch(
  ws: string,
  storage: Storage | null,
  now = Date.now(),
): Promise<string> {
  const { authorizeUrl } = await api<StartFoundrySlackUserSearchResponse>(
    searchPath(ws) + ":start",
    {},
  );
  let url: URL;
  try {
    url = new URL(authorizeUrl || "");
  } catch {
    throw new Error("Slack’s page didn’t come back. Try again.");
  }
  if (url.protocol !== "https:" && url.protocol !== "http:")
    throw new Error("Slack’s page didn’t come back. Try again.");
  try {
    if (!storage) throw new Error("no storage");
    storage.setItem(CONNECT_KEY, JSON.stringify({ workspaceId: ws, at: now }));
  } catch {
    throw new Error(
      "This browser blocks what the sign-in keeps in this tab. Allow site data for Foundry, then connect again.",
    );
  }
  await trackBeforeLeaving("slack_search_connect_started");
  return url.toString();
}

/** Why a Slack sign-in failed, in a word for analytics. */
export type SlackConnectFailure =
  | "cancelled"
  | "expired"
  | "refused"
  | "team"
  | "not_a_member"
  | "scopes"
  | "user_taken"
  | "linked_elsewhere"
  | "not_installed"
  | "agent_disabled"
  | "unavailable"
  | "error";

/**
 * Why a sign-in's start or finish was refused, in a word.
 *
 * @example
 * connectFailure(new ApiError("taken", 400, 9, [{ reason: "FOUNDRY_SLACK_USER_TAKEN" }])); // "user_taken"
 * connectFailure(new TypeError("Failed to fetch")); // "error"
 */
export function connectFailure(error: unknown): SlackConnectFailure {
  switch (slackReason(error)) {
    case "FOUNDRY_SLACK_CANCELLED":
      return "cancelled";
    case "FOUNDRY_SLACK_CONNECT_EXPIRED":
      return "expired";
    case "FOUNDRY_SLACK_REFUSED":
      return "refused";
    case "FOUNDRY_SLACK_CONNECT_TEAM":
      return "team";
    case "FOUNDRY_SLACK_CONNECT_NOT_A_MEMBER":
      return "not_a_member";
    case "FOUNDRY_SLACK_SCOPES":
      return "scopes";
    case "FOUNDRY_SLACK_USER_TAKEN":
      return "user_taken";
    case "FOUNDRY_SLACK_LINKED_ELSEWHERE":
      return "linked_elsewhere";
    case "FOUNDRY_SLACK_APP_NOT_INSTALLED":
      return "not_installed";
    case "FOUNDRY_AGENT_DISABLED":
      return "agent_disabled";
    case "FOUNDRY_SLACK_USER_SEARCH_DISABLED":
    case "FOUNDRY_SLACK_DISABLED":
      return "unavailable";
    default:
      return "error";
  }
}

/** Reports a failed sign-in's reason, once, as the page shows it. */
export const connectFailed = (reason: SlackConnectFailure) =>
  trackEvent("slack_search_connect_failed", { reason });

/**
 * Finishes the caller's sign-in with what Slack returned: the sign-in, or
 * the refusal thrown as it came (reported first: Slack's error as the
 * person's cancel or Slack's refusal, never the WFE's FOUNDRY_SLACK_CANCELLED
 * that spending its state answers).
 */
export async function finishSlackSearch(
  ws: string,
  answer: FinishFoundrySlackUserSearchRequest,
): Promise<SlackSearchView> {
  try {
    const { search } = await api<FoundrySlackUserSearchResponse>(
      searchPath(ws) + ":finish",
      answer,
    );
    const view = slackSearchView(search);
    trackEvent("slack_search_connected", {
      conversations:
        view.kind === "connected" && view.conversations.length === 4
          ? "all"
          : "some",
    });
    return view;
  } catch (e) {
    connectFailed(
      "error" in answer
        ? slackReturnFailure(answer.error) === "cancelled"
          ? "cancelled"
          : "refused"
        : connectFailure(e),
    );
    throw e;
  }
}

/**
 * What /slack/connected says of a return that carried no code, in words of
 * its own: Slack's `error` is never shown, since anyone can send a link
 * with any text in it.
 *
 * @example
 * slackConnectCopy("access_denied").title; // "Your Slack wasn’t connected"
 * slackConnectCopy("invalid_scope").title; // "Slack didn’t connect your account"
 */
export const slackConnectCopy = (
  error: string,
): { title: string; text: string } =>
  slackReturnFailure(error) === "cancelled"
    ? {
        title: "Your Slack wasn’t connected",
        text: "Signing in to Slack was cancelled. Connect it again from Founder in Slack whenever you’re ready.",
      }
    : {
        title: "Slack didn’t connect your account",
        text: "Slack didn’t finish the sign-in. Connect your Slack again from Founder in Slack.",
      };

/**
 * Removes the caller's sign-in: Helix asks Slack to revoke it and deletes
 * it either way, keeping their link.
 */
export async function disconnectSlackSearch(
  ws: string,
): Promise<SlackSearchView> {
  const { search } = await api<FoundrySlackUserSearchResponse>(
    searchPath(ws),
    undefined,
    "DELETE",
  );
  trackEvent("slack_search_disconnected");
  return slackSearchView(search);
}
