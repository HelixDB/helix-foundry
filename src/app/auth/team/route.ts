import { teamConfig } from "@/server/config";
import { TEAM } from "@/shared/deployment";

export const dynamic = "force-dynamic";
export const runtime = "nodejs";

// GET /auth/team: what a team build's sign-in page shows, set when the
// install starts rather than when the site is built: { ssoLabel }, the
// button's words (FOUNDRY_SSO_LABEL). Not found in any other build.
export function GET() {
  const config = TEAM ? teamConfig() : null;
  if (!config) return new Response(null, { status: 404 });
  return Response.json(
    { ssoLabel: config.ssoLabel },
    { headers: { "Cache-Control": "no-store" } },
  );
}
