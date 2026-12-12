// Why a team build's sign-in came back to /login: the ?error= of
// /auth/login and /login/callback (src/server/team.ts), each with its own
// words on the sign-in page (src/web/sign-in.tsx). One reason per cause:
// `request` a link /auth/login can't start from, `unavailable` the install's
// API away or answering what it shouldn't, `not_configured` an install still
// waiting for its client secret, `not_allowed` an account the install doesn't
// let in, `exchange_failed` the identity provider refusing the code or its
// token not verifying, `provider_error` the identity provider's own ?error=,
// `missing_code` and `invalid_state` a callback without its code or state,
// `missing_flow_cookie` a browser without the sign-in it started, and
// `flow_cookie_invalid` one past its 10 minutes or not this sign-in's.
export const TEAM_SIGN_IN_FAILURES = [
  "request",
  "unavailable",
  "not_configured",
  "not_allowed",
  "exchange_failed",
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

/** What the sign-in page reads at run time (GET /auth/team). */
export type TeamSignInSettings = { ssoLabel: string };
