import { expect, test } from "@playwright/test";
import {
  call,
  findingsRun,
  hasOwnerToken,
  type Json,
  loadVersion,
  type Sample,
  sampleOntology,
} from "./findings-api";

// An install whose provider is Ollama (run.sh, FOUNDRY_STACK_EXCLUDED=1): findings leaves the swarm out from the
// provider's kind alone, so nothing here calls a model server. The run still publishes insights, the swarm is paused
// with its reason, and the Decisions page says why. An OpenAI-compatible server taking two calls or fewer is left out
// the same way (swarm.Allowed, api findingsAI); only its settings need a probed server, so unit tests hold it.

test.skip(
  !hasOwnerToken() || !process.env.FOUNDRY_STACK_EXCLUDED,
  "run through tests/stack/run.sh with FOUNDRY_STACK_EXCLUDED=1",
);
test.use({ trace: "off" });

let sample: Sample;

test.beforeAll(async () => {
  sample = await sampleOntology("Acme excluded", "acme-eval-db");
});

test("an Ollama install gets insights and no decisions, and the Decisions page says why", async ({
  page,
}) => {
  await call("PATCH", sample.f("/findings-settings"), { agentEnabled: true });
  const { settings } = await call("GET", sample.f("/findings-settings"));
  expect(settings.agentAvailable).toBe(false);
  expect(settings.agentUnavailableReason).toMatch(
    /Decisions need an AI provider that takes several calls at once/,
  );

  const { findings, latestRun } = await findingsRun(
    sample,
    await loadVersion(sample),
  );
  expect(latestRun.agent).toBe("FOUNDRY_FINDING_AGENT_STATE_PAUSED");
  expect(latestRun.agentReason).toBe(
    "excluded: Ollama serves one call at a time, which would hold a person's question",
  );
  expect(
    (findings as Json[]).filter(
      (x) => x.kind === "FOUNDRY_FINDING_KIND_INSIGHT",
    ).length,
  ).toBeGreaterThan(0);
  expect(
    (findings as Json[]).every(
      (x) => x.origin !== "FOUNDRY_FINDING_ORIGIN_AGENT",
    ),
  ).toBe(true);
  expect(latestRun.usdMicros ?? "0").toBe("0");

  await page.goto(`/decisions/${sample.ontologyId}`);
  await expect(
    page.getByText(/Decisions need an AI provider that takes several calls/),
  ).toBeVisible();
});
