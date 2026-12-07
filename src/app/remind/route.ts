import { checkBotId } from "botid/server";
import type { NextRequest } from "next/server";
import { handleRemind, remindersConfig } from "@/server/reminders";
import type { RemindOffer } from "@/shared/reminders";

export const dynamic = "force-dynamic";
export const runtime = "nodejs";

// The sign-in page's reminder form on a phone (src/web/remind.tsx).
//
// GET /remind says whether this site takes reminders (it has the door's
// secret, src/server/reminders.ts), so the page asks for an email only where
// one can be kept.
//
// POST /remind takes the form: src/server/reminders.ts checks it and asks
// Foundry's door to remind the address. On the hosted stamps Vercel BotID
// runs first: the form starts BotID's client (src/web/botid.ts), which marks
// its request, and checkBotId reads the mark. Other builds (the mock, e2e,
// pnpm dev) have no BotID.
const BOTID = process.env.NEXT_PUBLIC_BOTID === "1";

export function GET() {
  const offer: RemindOffer = { available: remindersConfig() !== null };
  return Response.json(offer, { headers: { "Cache-Control": "no-store" } });
}

export async function POST(request: NextRequest) {
  return handleRemind(request, {
    config: remindersConfig(),
    isBot: BOTID ? async () => (await checkBotId()).isBot : undefined,
  });
}
