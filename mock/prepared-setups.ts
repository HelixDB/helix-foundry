import type { IncomingMessage, ServerResponse } from "node:http";
import type { PreparedSetup } from "../src/shared/prepared-setup";

// Helix's assets CDN, for the setups prepared for a company
// (src/server/prepared-setup.ts): GET /docs/foundry/setups/<token>.json. It
// holds one, for Globex, and answers 403 for any other, as the CDN does.

export const MOCK_SETUP_TOKEN = "globex-abcdefghij234567klmn";

export const MOCK_SETUP: PreparedSetup & { v: 1 } = {
  v: 1,
  domain: "globex.example",
  companyName: "Globex",
  lead: "Ask which customer orders a late supplier shipment will hold up, and which of them carry a penalty.",
  summary:
    "Globex makes industrial pumps and sells them to utilities and factories, with service contracts for the pumps it installs.",
  questions: [
    {
      question: "Who will use this, and what will they do with the answers?",
      bestGuess: "Operations planners, to decide which orders to move first",
    },
    {
      question: "When does an order count as late?",
      bestGuess: "When it ships after the date its contract promises",
    },
  ],
  goal: "Operations planners use this to see what a late shipment affects.\nWhich open orders wait on a late supplier shipment?\nWhich of those orders carry a late-delivery penalty, and how much?\nWhich suppliers were late most often in the last six months?\nAn order is late when it ships after the date its contract promises.",
  name: "Globex operations",
  sources: [
    { kind: "postgres", for: "Orders, parts and shipments" },
    { kind: "salesforce", for: "Accounts and their orders" },
    { kind: "documents", for: "Contracts with penalty clauses" },
  ],
};

export function handlePreparedSetup(
  req: IncomingMessage,
  res: ServerResponse,
  url: URL,
): boolean {
  if (req.method !== "GET" || !url.pathname.startsWith("/docs/foundry/setups/"))
    return false;
  const found =
    url.pathname === `/docs/foundry/setups/${MOCK_SETUP_TOKEN}.json`;
  res.writeHead(found ? 200 : 403, {
    "Content-Type": found ? "application/json" : "application/xml",
  });
  res.end(found ? JSON.stringify(MOCK_SETUP) : "<Error>AccessDenied</Error>");
  return true;
}
