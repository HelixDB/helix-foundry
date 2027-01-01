import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

// contract/ is what the site is written and tested against, and backend/ what
// it talks to: `pnpm contract:sync` copies one from the other, so they never
// differ. A contract change that skips it fails here.
const COPIED: ReadonlyArray<readonly [site: string, backend: string]> = [
  [
    "contract/foundry.swagger.json",
    "backend/pb/gen/openapiv2/helix/foundry/v1/foundry.swagger.json",
  ],
  [
    "contract/directory.swagger.json",
    "backend/pb/gen/openapiv2/helix/foundry/directory/v1/directory.swagger.json",
  ],
  [
    "contract/audit-actions.json",
    "backend/workspace/audit/testdata/actions.json",
  ],
  [
    "contract/role-uses.json",
    "backend/workspace/access/testdata/role-uses.json",
  ],
  [
    "contract/plan-work.json",
    "backend/workspace/access/testdata/plan-work.json",
  ],
  ["contract/free-mail.json", "backend/data/enrichment/free_mail.json"],
  ...[
    "read_request.json",
    "read_result.json",
    "ask_request.json",
    "ask_event.json",
    "ask_result.json",
    "probe_result.json",
    "audit_result.json",
    "check_result.json",
    "assess_result.json",
    "turn_result.json",
    "revise_request.json",
    "revise_result.json",
    "plan_request.json",
    "plan_result.json",
    "catalog.json",
    "VERSION",
  ].map(
    (file) =>
      [
        `contract/ontology_agent/${file}`,
        `backend/pb/proto/ontology_agent/v1/schema/${file}`,
      ] as const,
  ),
];

describe("the vendored contract", () => {
  it.each(COPIED)("%s is %s", (site, backend) => {
    expect(readFileSync(site, "utf8")).toBe(readFileSync(backend, "utf8"));
  });
});
