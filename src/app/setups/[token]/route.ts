import { readPreparedSetup } from "@/server/prepared-setup";

export const dynamic = "force-dynamic";
export const runtime = "nodejs";

// GET /setups/<token>: a prepared setup (src/server/prepared-setup.ts) for
// the wizard to start from, signed in or not, as its page shows it to anyone
// with the link.
export async function GET(
  _: Request,
  { params }: { params: Promise<{ token: string }> },
) {
  const read = await readPreparedSetup((await params).token);
  // As its file has it, for parsePreparedSetup to read again there.
  const body = read.kind === "found" ? { v: 1, ...read.setup } : null;
  return Response.json(body, {
    status: { found: 200, missing: 404, failed: 502 }[read.kind],
    headers: {
      "Cache-Control": "no-store",
      "X-Robots-Tag": "noindex, nofollow",
    },
  });
}
