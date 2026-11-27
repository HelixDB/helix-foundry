import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { answersText } from "../../scripts/findings-answers";

// The mock graph's answers in backend/findings/testdata/mock/answers.json are
// generated (pnpm tsx scripts/findings-answers.ts), and the findings built
// over them (go test ./findings -run TestMockGolden) fail with them when
// stale, as event-pieces.json does: a change to the mock graph, its read
// engine or the plan fails here until the file is written again.

describe("the findings fixtures", () => {
  it("hold the mock graph's answers as it gives them now", async () => {
    const have = readFileSync(
      new URL(
        "../../backend/findings/testdata/mock/answers.json",
        import.meta.url,
      ),
      "utf8",
    );
    expect(await answersText()).toBe(have);
  }, 30_000);
});
