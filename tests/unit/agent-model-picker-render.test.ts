import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AgentThreadResponse, FoundryAi } from "@/shared/wfe";
import { Composer } from "@/web/areas/agent/dock";
import { pickKey } from "@/web/areas/agent/model";
import { aiKey } from "@/web/areas/workspace/ai-api";
import { WorkspaceContext } from "@/web/ui";

// The composer's model chip (model-picker.tsx) as it first shows: the model
// the next message runs on and its effort once picked, from the thread's
// newest turn, else the workspace's last pick kept in this browser while it
// is still offered, else the default; none for a grantee or where nothing
// is offered.

const HIGH = "FOUNDRY_AGENT_EFFORT_HIGH" as const;
const EFFORTS = [
  "FOUNDRY_AGENT_EFFORT_LOW",
  "FOUNDRY_AGENT_EFFORT_MEDIUM",
  HIGH,
] as const;
const AI: FoundryAi = {
  default: {
    kind: "FOUNDRY_AI_KIND_ANTHROPIC",
    models: { ask: { name: "claude-sonnet-5-5" } },
  },
  agentModels: [
    { id: "claude-sonnet-5-5", efforts: [...EFFORTS], default: true },
    { id: "claude-opus-5-5", efforts: [...EFFORTS] },
  ],
};

function render({
  ai = AI,
  grantee = false,
  thread,
}: {
  ai?: FoundryAi;
  grantee?: boolean;
  thread?: AgentThreadResponse;
} = {}) {
  const qc = new QueryClient();
  qc.setQueryData(aiKey("ws_1"), ai);
  return renderToStaticMarkup(
    createElement(
      QueryClientProvider,
      { client: qc },
      createElement(
        WorkspaceContext.Provider,
        {
          value: {
            id: "ws_1",
            slug: "acme",
            name: "Acme",
            role: "member",
            user: { id: "usr_1", name: "Eve", email: "eve@example.com" },
            onboarding: false,
            grantee,
            granted: [],
            partial: [],
            workflows: true,
            notify: () => {},
          },
        },
        createElement(
          MemoryRouter,
          { initialEntries: ["/dashboards"] },
          createElement(Composer, {
            threadId: thread?.thread.id ?? "",
            thread,
            runtime: "api",
            hostState: "ready",
            onSent: () => {},
          }),
        ),
      ),
    ),
  );
}

/** A browser's storage holding the workspace's last pick. */
function keep(value: string) {
  const store = new Map([[pickKey("ws_1"), value]]);
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => store.set(k, v),
    removeItem: (k: string) => store.delete(k),
  });
}
afterEach(() => vi.unstubAllGlobals());

const chip = (html: string) =>
  /aria-label="(Model: [^"]*)"/.exec(html)?.[1]?.replace(/&#x27;|&#39;/g, "'");

describe("the model chip", () => {
  it("names the default model, by its maker's mark, with no effort", () => {
    const html = render();
    expect(chip(html)).toBe(
      "Model: claude-sonnet-5-5. Choose the model Founder runs on",
    );
    expect(html).toContain('src="/providers/claude.svg"');
    expect(html).toContain('aria-haspopup="menu"');
  });

  it("shows the thread's newest turn's pick", () => {
    const html = render({
      thread: {
        thread: { id: "thr_1", runtime: "api" },
        turns: [
          { id: "t1", status: "done" },
          { id: "t2", status: "done", model: "claude-opus-5-5", effort: HIGH },
        ],
      },
    });
    expect(chip(html)).toBe(
      "Model: claude-opus-5-5, High effort. Choose the model Founder runs on",
    );
  });

  it("starts a new thread on the workspace's last pick while it is offered, else on the default", () => {
    keep(JSON.stringify({ model: "claude-opus-5-5", effort: HIGH }));
    expect(chip(render())).toBe(
      "Model: claude-opus-5-5, High effort. Choose the model Founder runs on",
    );
    keep(JSON.stringify({ model: "gpt-6-astra", effort: HIGH }));
    expect(chip(render())).toBe(
      "Model: claude-sonnet-5-5. Choose the model Founder runs on",
    );
    keep("{not json");
    expect(chip(render())).toBe(
      "Model: claude-sonnet-5-5. Choose the model Founder runs on",
    );
  });

  it("shows a pick of a model beside the default by its own provider's mark", () => {
    keep(JSON.stringify({ model: "gpt-6.1-sol" }));
    const html = render({
      ai: {
        ...AI,
        agentModels: [
          ...AI.agentModels!.map((m) => ({
            ...m,
            kind: "FOUNDRY_AI_KIND_ANTHROPIC" as const,
          })),
          {
            id: "gpt-6.1-sol",
            efforts: [...EFFORTS],
            kind: "FOUNDRY_AI_KIND_OPENAI",
          },
        ],
      },
    });
    expect(chip(html)).toBe(
      "Model: gpt-6.1-sol. Choose the model Founder runs on",
    );
    expect(html).toContain("wk-vendor-openai");
    expect(html).not.toContain('src="/providers/claude.svg"');
  });

  it("isn't shown to a grantee, nor while the setting offers nothing", () => {
    expect(chip(render({ grantee: true }))).toBeUndefined();
    expect(chip(render({ ai: { ...AI, agentModels: [] } }))).toBeUndefined();
  });
});
