import { checkBotId } from "botid/server";
import type { NextRequest } from "next/server";
import {
  formConfig,
  handleRemind,
  remindersConfig,
} from "@/server/reminders";
import type { RemindOffer } from "@/shared/reminders";

export const dynamic = "force-dynamic";
export const runtime = "nodejs";

// The sign-in page's reminder form on a phone (src/web/remind.tsx).
//
// GET /remind says whether this site takes reminders (it has the door's
// secret and checks for bots, src/server/reminders.ts), so the page asks for
// an email only where one can be kept.
//
// POST /remind takes the form: src/server/reminders.ts checks it and asks
// Foundry's door to remind the address. On the hosted stamps Vercel BotID
// runs first: the form starts BotID's client (src/web/botid.ts), which marks
// its request, and checkBotId reads the mark. A build without BotID (another
// origin's, pnpm dev) takes no reminders, as if it had no secret, but for
// the mock's door on loopback (dev:mock, e2e): `formConfig`.
const isBot =
  process.env.NEXT_PUBLIC_BOTID === "1"
    ? async () => (await checkBotId()).isBot
    : null;

export function GET() {
  const offer: RemindOffer = {
    available: formConfig({ config: remindersConfig(), isBot }) !== null,
  };
  return Response.json(offer, { headers: { "Cache-Control": "no-store" } });
}

export async function POST(request: NextRequest) {
  return handleRemind(request, { config: remindersConfig(), isBot });
}
