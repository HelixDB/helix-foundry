// Why a team build's sign-in came back to /login: the ?error= of
// /auth/login and /login/callback (src/server/team.ts), each with its own
// words on the sign-in page (src/web/sign-in.tsx). One reason per cause:
// `request` a link /auth/login can't start from, `unavailable` the install's
// API away or answering what it shouldn't, `not_configured` an install still
// waiting for its client secret, `not_allowed` an account the install doesn't
// let in (the API's words for it are shown as they come: see
// TeamSignInSettings), `exchange_failed` the identity provider refusing the
// code or its token not verifying, `provider_unavailable` the identity
// provider's settings (its discovery document) unreadable to the API,
// `provider_error` the identity provider's own ?error=,
// `missing_code` and `invalid_state` a callback without its code or state,
// `missing_flow_cookie` a browser without the sign-in it started, and
// `flow_cookie_invalid` one past its 10 minutes or not this sign-in's.
export const TEAM_SIGN_IN_FAILURES = [
  "request",
  "unavailable",
  "not_configured",
  "not_allowed",
  "exchange_failed",
  "provider_unavailable",
  "provider_error",
  "missing_code",
  "invalid_state",
  "missing_flow_cookie",
  "flow_cookie_invalid",
] as const;

export type TeamSignInFailure = (typeof TEAM_SIGN_IN_FAILURES)[number];

export const isTeamSignInFailure = (
  code: string | null,
): code is TeamSignInFailure =>
  !!code && (TEAM_SIGN_IN_FAILURES as readonly string[]).includes(code);

/**
 * What the sign-in page reads at run time (GET /auth/team): the button's
 * words, and the API's own words for why it didn't let the last sign-in in
 * (`not_allowed`), kept by the callback in a cookie only this route reads,
 * once, so no link can put words on the page.
 */
export type TeamSignInSettings = { ssoLabel: string; refusal?: string };

/** The most of the API's words the page shows: plain text, one line. */
export const TEAM_REFUSAL_MAX = 300;

/** The API's words made safe to keep and show: "" for none. */
export const teamRefusal = (message: unknown) =>
  typeof message === "string"
    ? message
        // Control and format characters (bidi overrides among them) out.
        .replace(/[\p{Cc}\p{Cf}]/gu, " ")
        .replace(/\s+/g, " ")
        .trim()
        .slice(0, TEAM_REFUSAL_MAX)
    : "";
