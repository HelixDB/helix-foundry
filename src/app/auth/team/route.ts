import { teamConfig } from "@/server/config";
import { teamSettingsResponse } from "@/server/team";
import { TEAM } from "@/shared/deployment";

export const dynamic = "force-dynamic";
export const runtime = "nodejs";

// GET /auth/team: what a team build's sign-in page shows, set when the
// install starts rather than when the site is built: { ssoLabel, refusal? },
// the button's words (FOUNDRY_SSO_LABEL) and the API's own words for why the
// last sign-in wasn't let in, read once. Not found in any other build.
export function GET(request: Request) {
  const config = TEAM ? teamConfig() : null;
  return config
    ? teamSettingsResponse(request, config)
    : new Response(null, { status: 404 });
}
