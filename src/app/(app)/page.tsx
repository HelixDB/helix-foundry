import { cookies } from "next/headers";
import { redirect } from "next/navigation";
import { authConfig } from "@/server/config";
import { SELF_HOSTED } from "@/shared/deployment";

type Props = {
  searchParams: Promise<Record<string, string | string[] | undefined>>;
};

// `/` has no page of its own. A visitor without a session goes to sign-in,
// Foundry's front door, keeping the link's query (its `utm_*`). Anyone with one, and
// every local or team build (sign-in is the app's), opens the app on Ask, as the app's own `/`
// does, keeping the query but `via` (an old reminder's or README's link); a
// session that has run out is the app's to send to sign-in.
export default async function Home({ searchParams }: Props) {
  const all = Object.entries(await searchParams).flatMap(([key, value]) =>
    [value ?? []].flat().map((v) => [key, v]),
  );
  const session = authConfig()?.sessionCookie;
  if (!SELF_HOSTED && !(session && (await cookies()).has(session))) {
    const query = new URLSearchParams(all).toString();
    redirect(query ? `/login?${query}` : "/login");
  }
  const query = new URLSearchParams(
    all.filter(([key]) => key !== "via"),
  ).toString();
  redirect(query ? `/ask?${query}` : "/ask");
}
