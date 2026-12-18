import type { NextRequest } from "next/server";
import { invitationLanding } from "@/server/invitation";
import { SELF_HOSTED } from "@/shared/deployment";

export const dynamic = "force-dynamic";
export const runtime = "nodejs";

// Where the WFE's /invited sends an invitation sent from Foundry (its
// wfe.invited.foundry_success_url). See src/server/invitation.ts. A local or
// team build emails no invitations.
export function GET(request: NextRequest) {
  return SELF_HOSTED
    ? new Response(null, { status: 404 })
    : invitationLanding(request);
}
