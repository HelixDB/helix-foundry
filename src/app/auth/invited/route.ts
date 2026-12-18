import type { NextRequest } from "next/server";
import { invitationState } from "@/server/invitation";
import { SELF_HOSTED } from "@/shared/deployment";

export const dynamic = "force-dynamic";
export const runtime = "nodejs";

// GET /auth/invited: the invitation this browser holds, for /login/invited.
// See src/server/invitation.ts.
export function GET(request: NextRequest) {
  return SELF_HOSTED
    ? new Response(null, { status: 404 })
    : invitationState(request);
}
