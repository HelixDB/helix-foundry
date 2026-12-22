import concurrently from "concurrently";
import { devPorts, localMockEnv, mockEnv, teamMockEnv } from "../mock/env";

// pnpm dev:mock: the mock WFE and `next dev`, wired together. Open
// http://localhost:3000 and sign in with any provider; no accounts needed.
// Acme's General starts with a CSV and a JSON document here, not in tests,
// and Acme has "Contracts by area", an ontology split into subgraphs.
// pnpm dev:mock:local (`local`): a local build, already signed in as Ada.
// pnpm dev:mock:team (`team`): a team build; Sign in with Acme SSO signs in
// as anyone at the mock's identity provider, ada@example.com being an owner.
const mode = process.argv[2];
const env = (
  mode === "local" ? localMockEnv : mode === "team" ? teamMockEnv : mockEnv
)(devPorts);
const { result } = concurrently(
  [
    {
      name: "mock",
      command: "tsx watch mock/server.ts",
      env: {
        ...env,
        MOCK_DOCUMENT_FIXTURES: "1",
        MOCK_SUBGRAPH_FIXTURES: "1",
      },
    },
    { name: "web", command: `next dev --port ${devPorts.app}`, env },
  ],
  { killOthersOn: ["failure", "success"], prefixColors: ["magenta", "cyan"] },
);
result.catch(() => process.exit(1));
