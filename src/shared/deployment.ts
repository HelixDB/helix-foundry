// Which Foundry this build is, fixed by `next build` (NEXT_PUBLIC_FOUNDRY_MODE,
// checked in next.config.ts):
// - unset: the hosted site. People sign in through WorkOS, workspaces have
//   members, and Foundry Pro is billed.
// - "local": a copy someone runs on their own machine. It serves only loopback
//   hosts, has one owner and no sign-in, team or billing, and /papi sends the
//   API a token shared with it (src/server/local.ts).
// - "team": a company's own install in its cloud (BYOC). People sign in with
//   the company's identity provider through the install's API
//   (src/server/team.ts), and the one workspace has owners, admins and
//   members, but nothing talks to Helix: no billing, Helix dashboard, Helix
//   MCP, relay or analytics.
export const LOCAL = process.env.NEXT_PUBLIC_FOUNDRY_MODE === "local";
export const TEAM = process.env.NEXT_PUBLIC_FOUNDRY_MODE === "team";

// A build that runs outside Helix's cloud (local or team): it has no plans or
// billing, no Helix dashboard, Helix MCP, relay, analytics, public dashboard
// links, API sources, connector sign-ins through Helix's WorkOS, or People
// enrichment. LOCAL alone means one owner and no sign-in.
export const SELF_HOSTED = LOCAL || TEAM;

// Whether this build has Founder (areas/agent; NEXT_PUBLIC_FOUNDRY_ASSISTANT,
// set in next.config.ts: every build). With it, a member who isn't a grantee asks
// Founder on /ask; the Analyst answers under it.
export const FOUNDER = !!process.env.NEXT_PUBLIC_FOUNDRY_ASSISTANT;
