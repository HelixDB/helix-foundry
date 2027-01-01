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

// Whether pages say what AI work cost, in dollars: an install's own money. A
// hosted plan includes its AI, which pages say only as a share of it
// (Settings › Usage).
export const SHOWS_COST = SELF_HOSTED;

// Whether this build has Founder (areas/agent; NEXT_PUBLIC_FOUNDRY_ASSISTANT,
// set in next.config.ts: every build). With it, a member who isn't a grantee asks
// Founder on /ask; the Analyst answers under it.
export const FOUNDER = !!process.env.NEXT_PUBLIC_FOUNDRY_ASSISTANT;

// Whether this build offers Clay (connector kind clay: an event source a Clay
// table's HTTP API column POSTs rows to, with no client_token, sharing an API
// source's push machinery). It needs
// the stamp's HTTP door (NEXT_PUBLIC_HELIX_EVENTS_URL) and a door that gives a
// send without a client_token one of its own (NEXT_PUBLIC_FOUNDRY_CLAY, set in
// next.config.ts: dev and the mock, not prod, whose door still requires one).
export const CLAY =
  !!process.env.NEXT_PUBLIC_FOUNDRY_CLAY &&
  !!process.env.NEXT_PUBLIC_HELIX_EVENTS_URL;
