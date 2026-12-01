import { describe, expect, it } from "vitest";
import { localOnboardingPrompt } from "@/web/areas/ontology/local-onboarding-prompt";
import {
  onboardingPrompt,
  type OnboardingPromptInput,
} from "@/web/areas/ontology/onboarding-prompt";

const input: OnboardingPromptInput = {
  origin: "https://foundry.example.com",
  mcpUrl: "https://mcp.example.com/mcp",
  workspace: { id: "ws1", name: "Acme" },
  ontology: null,
  connectors: [],
  sets: [],
  kinds: [],
};

// Generating again after a review builds on the reviewed draft, so what the
// agent drafted isn't drafted afresh; starting over is the user's own ask.
describe("the onboarding prompts' second generation", () => {
  it("builds on the reviewed draft, and starts over only when asked", () => {
    const text = onboardingPrompt(input);
    expect(text).toContain(
      '`"base_version_id": "<the draft’s id>"` so it builds on this draft',
    );
    expect(text).toContain(
      'send `"from_scratch": true` instead only if I ask to start over.',
    );
    expect(text).toContain("a draft that ran out of budget can’t be built on");
  });

  it("says the same locally", () => {
    const text = localOnboardingPrompt(input);
    expect(text).toContain(
      "base_version_id the draft's id, so it builds on the draft",
    );
    expect(text).toContain("from_scratch: true only if I ask to start over");
  });
});
