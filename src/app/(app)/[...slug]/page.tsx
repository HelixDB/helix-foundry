import FoundryApp from "@/web/main";

// Every path but / (../page.tsx, a redirect) that is not a route handler (/auth,
// /login/callback, /papi) is the single-page app; react-router owns the URL
// from here. Each is rendered once, the first time it is asked for: the
// frame its page opens on, and the names of the app's files, which the
// browser fetches at once.
export function generateStaticParams() {
  return [];
}

export default async function Page({
  params,
}: {
  params: Promise<{ slug: string[] }>;
}) {
  return <FoundryApp path={`/${(await params).slug.join("/")}`} />;
}
