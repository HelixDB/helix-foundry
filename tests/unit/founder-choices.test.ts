import { describe, expect, it } from "vitest";
import type {
  FoundryAgentHost,
  FoundryAgentModel,
  FoundryAi,
} from "@/shared/wfe";
import {
  founderAlso,
  founderAlsoDisclosure,
  founderChoices,
  modelVendor,
  type FounderChoices,
} from "@/web/areas/workspace/ai-api";
import {
  offeredPick,
  parsePick,
  pickKey,
  turnPick,
} from "@/web/areas/agent/model";

// What a Founder message may pick (ai-api.ts founderChoices) and how a pick
// is kept to it (agent/model.ts): the composer sends only what the backend
// accepts.

const ALL = [
  "FOUNDRY_AGENT_EFFORT_LOW",
  "FOUNDRY_AGENT_EFFORT_MEDIUM",
  "FOUNDRY_AGENT_EFFORT_HIGH",
] as const;
const offer = (
  id: string,
  more: Partial<FoundryAgentModel> = {},
): FoundryAgentModel => ({ id, label: id, efforts: [...ALL], ...more });

describe("founderChoices on Foundry's worker", () => {
  it("offers Helix's Claude at low where the model thinks unasked and off where it doesn't, priced next to the default", () => {
    const ai: FoundryAi = {
      default: {
        kind: "FOUNDRY_AI_KIND_ANTHROPIC",
        models: { ask: { name: "claude-sonnet-5-5" } },
      },
      agentModels: [
        offer("claude-sonnet-5-5", { default: true }),
        offer("claude-opus-5-5"),
        offer("claude-opus-5"),
        offer("claude-haiku-5-5"),
      ],
    };
    expect(founderChoices({ runtime: "api", ai })).toEqual({
      default: "claude-sonnet-5-5",
      models: [
        {
          id: "claude-sonnet-5-5",
          label: "claude-sonnet-5-5",
          vendor: "claude",
          efforts: [...ALL],
          // Without thinking it declines more: with no effort picked, at low.
          defaultEffort: "low",
          price: 1,
        },
        {
          id: "claude-opus-5-5",
          label: "claude-opus-5-5",
          vendor: "claude",
          efforts: [...ALL],
          // It always thinks: with no effort picked, at low.
          defaultEffort: "low",
          // $4 + $20 over $2 + $10.
          price: 2,
        },
        {
          id: "claude-opus-5",
          label: "claude-opus-5",
          vendor: "claude",
          efforts: [...ALL],
          // It thinks at low too, so that it calls tools rather than writing
          // them.
          defaultEffort: "low",
          price: expect.closeTo(2.5),
        },
        {
          id: "claude-haiku-5-5",
          label: "claude-haiku-5-5",
          vendor: "claude",
          efforts: [...ALL],
          defaultEffort: "off",
          price: expect.closeTo(0.05),
        },
      ],
    });
  });

  it("runs the OpenAI wires at low by default, and prices an Azure deployment as the model it runs", () => {
    const openai = founderChoices({
      runtime: "api",
      ai: {
        active: {
          id: "c",
          kind: "FOUNDRY_AI_KIND_OPENAI",
          models: { ask: { name: "gpt-6.1-sol" } },
        },
        agentModels: [offer("gpt-6.1-sol", { default: true })],
      },
    })!;
    expect(openai.models[0]).toMatchObject({
      vendor: "openai",
      defaultEffort: "low",
    });
    const azure = founderChoices({
      runtime: "api",
      ai: {
        active: {
          id: "c",
          kind: "FOUNDRY_AI_KIND_AZURE_OPENAI",
          models: {
            ask: { name: "prod-sol", tableAs: "gpt-6.1-sol" },
            extract: { name: "prod-luna", tableAs: "gpt-6-luna" },
          },
        },
        agentModels: [
          offer("prod-sol", { default: true }),
          offer("prod-luna", { efforts: [] }),
        ],
      },
    })!;
    expect(azure.models).toEqual([
      expect.objectContaining({ id: "prod-sol", vendor: "openai", price: 1 }),
      // $0.1 + $0.5 over $2 + $10.
      expect.objectContaining({
        id: "prod-luna",
        efforts: [],
        price: expect.closeTo(0.05),
      }),
    ]);
  });

  it("names a Bedrock model's maker by its name, and a custom server's or Ollama's by none", () => {
    const bedrock = founderChoices({
      runtime: "api",
      ai: {
        active: {
          id: "c",
          kind: "FOUNDRY_AI_KIND_BEDROCK",
          models: { ask: { name: "global.anthropic.claude-sonnet-5-5" } },
        },
        agentModels: [
          offer("global.anthropic.claude-sonnet-5-5", {
            default: true,
            efforts: [],
          }),
          offer("global.amazon.nova-2-lite-v1:0", { efforts: [] }),
        ],
      },
    })!;
    expect(bedrock.models.map((m) => m.vendor)).toEqual(["claude", undefined]);
    expect(bedrock.models.every((m) => m.efforts.length === 0)).toBe(true);
    const ollama = founderChoices({
      runtime: "api",
      ai: {
        active: {
          id: "c",
          kind: "FOUNDRY_AI_KIND_OLLAMA",
          models: { ask: { name: "qwen3.5:4b", free: {} } },
        },
        agentModels: [offer("qwen3.5:4b", { default: true, efforts: [] })],
      },
    })!;
    // Free: no price to compare with.
    expect(ollama.models).toEqual([
      {
        id: "qwen3.5:4b",
        label: "qwen3.5:4b",
        efforts: [],
        defaultEffort: "low",
      },
    ]);
    const compat = founderChoices({
      runtime: "api",
      ai: {
        active: {
          id: "c",
          kind: "FOUNDRY_AI_KIND_OPENAI_COMPATIBLE",
          models: {
            ask: {
              name: "big",
              rates: { inputUsdPerMtok: "1", outputUsdPerMtok: "3" },
            },
            extract: {
              name: "small",
              rates: { inputUsdPerMtok: "0.5", outputUsdPerMtok: "1.5" },
            },
          },
        },
        agentModels: [offer("big", { default: true }), offer("small")],
      },
    })!;
    expect(compat.models.map((m) => [m.vendor, m.price])).toEqual([
      [undefined, 1],
      [undefined, 0.5],
    ]);
    const cohere = founderChoices({
      runtime: "api",
      ai: {
        active: { id: "c", kind: "FOUNDRY_AI_KIND_COHERE" },
        agentModels: [offer("command-a-03-2025", { default: true })],
      },
    })!;
    expect(cohere.models[0]!.vendor).toBe("cohere");
  });

  it("offers nothing while the setting offers no model, one per id, efforts low to high", () => {
    expect(founderChoices({ runtime: "api", ai: {} })).toBeUndefined();
    expect(
      founderChoices({ runtime: "api", ai: { agentModels: [] } }),
    ).toBeUndefined();
    const once = founderChoices({
      runtime: "api",
      ai: {
        default: { kind: "FOUNDRY_AI_KIND_ANTHROPIC" },
        agentModels: [
          offer("claude-sonnet-5-5", {
            default: true,
            efforts: [
              "FOUNDRY_AGENT_EFFORT_HIGH",
              "FOUNDRY_AGENT_EFFORT_UNSPECIFIED",
              "FOUNDRY_AGENT_EFFORT_LOW",
            ],
          }),
          offer("claude-sonnet-5-5"),
          offer(""),
        ],
      },
    })!;
    expect(once.models.map((m) => [m.id, m.efforts])).toEqual([
      [
        "claude-sonnet-5-5",
        ["FOUNDRY_AGENT_EFFORT_LOW", "FOUNDRY_AGENT_EFFORT_HIGH"],
      ],
    ]);
  });
});

describe("founderChoices beside the default", () => {
  const CLAUDE = "FOUNDRY_AI_KIND_ANTHROPIC",
    OPENAI = "FOUNDRY_AI_KIND_OPENAI";
  // Helix's Claude with Helix's OpenAI beside it, as the backend's
  // llm.Offers lists them: the default's models, then the extra's rows.
  const ai: FoundryAi = {
    default: {
      kind: CLAUDE,
      models: { ask: { name: "claude-sonnet-5-5" } },
    },
    agentModels: [
      offer("claude-sonnet-5-5", { default: true, kind: CLAUDE }),
      offer("claude-opus-5-5", { kind: CLAUDE }),
      offer("gpt-6-astra", { kind: OPENAI }),
      offer("gpt-6.1-sol", { kind: OPENAI }),
      offer("gpt-6-luna", { kind: OPENAI, efforts: [] }),
    ],
  };

  it("runs each model on its own provider: its mark, its effort with none picked, its row's price, under its provider's name", () => {
    expect(founderChoices({ runtime: "api", ai })).toEqual({
      default: "claude-sonnet-5-5",
      models: [
        {
          id: "claude-sonnet-5-5",
          label: "claude-sonnet-5-5",
          vendor: "claude",
          provider: "Claude",
          efforts: [...ALL],
          // Without thinking it declines more: with no effort picked, at low.
          defaultEffort: "low",
          price: 1,
        },
        {
          id: "claude-opus-5-5",
          label: "claude-opus-5-5",
          vendor: "claude",
          provider: "Claude",
          efforts: [...ALL],
          // It always thinks: with no effort picked, at low.
          defaultEffort: "low",
          price: 2,
        },
        {
          id: "gpt-6-astra",
          label: "gpt-6-astra",
          vendor: "openai",
          provider: "OpenAI",
          efforts: [...ALL],
          defaultEffort: "low",
          // $10 + $50 over $2 + $10.
          price: 5,
        },
        {
          id: "gpt-6.1-sol",
          label: "gpt-6.1-sol",
          vendor: "openai",
          provider: "OpenAI",
          efforts: [...ALL],
          defaultEffort: "low",
          price: 1,
        },
        {
          id: "gpt-6-luna",
          label: "gpt-6-luna",
          vendor: "openai",
          provider: "OpenAI",
          efforts: [],
          defaultEffort: "low",
          price: expect.closeTo(0.05),
        },
      ],
    });
  });

  it("keeps each provider's models together, the default's first, whatever order they come in", () => {
    const [first, ...rest] = ai.agentModels!;
    const mixed = founderChoices({
      runtime: "api",
      ai: { ...ai, agentModels: [rest[2]!, first!, rest[1]!, rest[0]!] },
    })!;
    expect(mixed.models.map((m) => [m.provider, m.id])).toEqual([
      ["Claude", "claude-sonnet-5-5"],
      ["Claude", "claude-opus-5-5"],
      ["OpenAI", "gpt-6.1-sol"],
      ["OpenAI", "gpt-6-astra"],
    ]);
  });

  it("names no provider where every model runs on the setting's, nor prices a model of a kind it doesn't know", () => {
    const own = founderChoices({
      runtime: "api",
      ai: { ...ai, agentModels: ai.agentModels!.slice(0, 2) },
    })!;
    expect(own.models.every((m) => m.provider === undefined)).toBe(true);
    const unknown = founderChoices({
      runtime: "api",
      ai: {
        agentModels: [
          offer("claude-sonnet-5-5", { default: true, kind: CLAUDE }),
          offer("mystery", { kind: "FOUNDRY_AI_KIND_UNSPECIFIED" }),
        ],
      },
    })!;
    // A kind it doesn't know runs on the setting's, which is none here.
    expect(unknown.models.map((m) => [m.id, m.provider, m.price])).toEqual([
      ["claude-sonnet-5-5", "Claude", 1],
      ["mystery", undefined, undefined],
    ]);
  });

  it("says on the default's card which providers beside it Founder may also run on", () => {
    expect(founderAlso(ai)).toBe("Founder can also run on OpenAI’s models.");
    expect(
      founderAlso({
        ...ai,
        agentModels: [
          ...ai.agentModels!,
          offer("command-a", { kind: "FOUNDRY_AI_KIND_COHERE" }),
        ],
      }),
    ).toBe("Founder can also run on OpenAI’s and Cohere’s models.");
    // None beside it, the workspace's own provider, or no default.
    expect(
      founderAlso({ ...ai, agentModels: ai.agentModels!.slice(0, 2) }),
    ).toBe("");
    expect(founderAlso({ ...ai, active: { id: "c", kind: OPENAI } })).toBe("");
    expect(founderAlso({ agentModels: ai.agentModels })).toBe("");
  });

  it("says where Founder's turns on each provider beside the default send the work", () => {
    expect(founderAlsoDisclosure(ai)).toBe(
      "Founder’s turns on OpenAI’s models: Sent to OpenAI under your API key, with response storage off.",
    );
    expect(
      founderAlsoDisclosure({
        ...ai,
        agentModels: [
          ...ai.agentModels!,
          offer("command-a", { kind: "FOUNDRY_AI_KIND_COHERE" }),
        ],
      }),
    ).toBe(
      "Founder’s turns on OpenAI’s models: Sent to OpenAI under your API key, with response storage off. " +
        "Founder’s turns on Cohere’s models: Sent to Cohere under your API key.",
    );
    // None beside it, the workspace's own provider, or no default.
    expect(
      founderAlsoDisclosure({
        ...ai,
        agentModels: ai.agentModels!.slice(0, 2),
      }),
    ).toBe("");
    expect(
      founderAlsoDisclosure({ ...ai, active: { id: "c", kind: OPENAI } }),
    ).toBe("");
    expect(founderAlsoDisclosure({ agentModels: ai.agentModels })).toBe("");
  });
});

describe("founderChoices on a helper", () => {
  const host = (
    online: boolean,
    models?: FoundryAgentModel[],
    runtime: "claude_code" | "codex" = "claude_code",
  ): FoundryAgentHost => ({
    id: `h${Math.random()}`,
    online,
    runtimes: [runtime],
    accounts: [{ runtime, state: "signed_in", ...(models && { models }) }],
  });

  it("offers what its one helper lists, at the CLI's default effort", () => {
    const choices = founderChoices({
      runtime: "claude_code",
      hosts: [
        host(true, [
          { id: "default", label: "Default (Opus)", default: true },
          { id: "sonnet", label: "Sonnet", efforts: [...ALL] },
          { id: "sonnet", label: "Sonnet again" },
          { id: "haiku" },
        ]),
        // Neither an offline helper nor another runtime's has a say.
        host(false, []),
        host(true, [], "codex"),
      ],
    });
    expect(choices).toEqual({
      default: "default",
      models: [
        {
          id: "default",
          label: "Default (Opus)",
          vendor: "claude",
          efforts: [],
          defaultEffort: "default",
        },
        {
          id: "sonnet",
          label: "Sonnet",
          vendor: "claude",
          efforts: [...ALL],
          defaultEffort: "default",
        },
        {
          id: "haiku",
          label: "haiku",
          vendor: "claude",
          efforts: [],
          defaultEffort: "default",
        },
      ],
    } satisfies FounderChoices);
  });

  it("offers only what every online helper running it lists, at the efforts all take, as any may take the turn", () => {
    const choices = founderChoices({
      runtime: "claude_code",
      hosts: [
        host(true, [
          { id: "default", default: true },
          { id: "sonnet", efforts: [...ALL] },
          { id: "haiku" },
        ]),
        host(true, [
          { id: "sonnet", efforts: ["FOUNDRY_AGENT_EFFORT_HIGH"] },
          { id: "default" },
        ]),
      ],
    })!;
    expect(choices.models.map((m) => [m.id, m.efforts])).toEqual([
      ["default", []],
      ["sonnet", ["FOUNDRY_AGENT_EFFORT_HIGH"]],
    ]);
    // The second doesn't flag it: no default both run with no pick.
    expect(choices.default).toBeUndefined();
    // One that lists none (too old to) takes no pick, so none is offered.
    expect(
      founderChoices({
        runtime: "claude_code",
        hosts: [host(true, [{ id: "sonnet" }]), host(true)],
      }),
    ).toBeUndefined();
  });

  it("names Codex's models OpenAI's, and offers none without a helper that lists them", () => {
    const codex = founderChoices({
      runtime: "codex",
      hosts: [host(true, [{ id: "gpt-6-codex" }], "codex")],
    })!;
    expect(codex.default).toBeUndefined();
    expect(codex.models[0]!.vendor).toBe("openai");
    expect(
      founderChoices({ runtime: "claude_code", hosts: [host(true)] }),
    ).toBeUndefined();
    expect(
      founderChoices({ runtime: "claude_code", hosts: [host(true, [])] }),
    ).toBeUndefined();
    expect(founderChoices({ runtime: "codex", hosts: [] })).toBeUndefined();
  });
});

describe("a pick", () => {
  const claude: FounderChoices = {
    default: "sonnet",
    models: [
      {
        id: "sonnet",
        label: "sonnet",
        efforts: [...ALL],
        defaultEffort: "off",
      },
      { id: "haiku", label: "haiku", efforts: [], defaultEffort: "off" },
    ],
  };
  const openai: FounderChoices = {
    default: "sol",
    models: [
      { id: "sol", label: "sol", efforts: [...ALL], defaultEffort: "low" },
    ],
  };

  it("is kept to what is offered: the default is no pick, a gone model none, an effort its model doesn't take dropped", () => {
    expect(offeredPick(claude, undefined)).toEqual({});
    expect(offeredPick(claude, { model: "sonnet" })).toEqual({});
    expect(
      offeredPick(claude, {
        model: "sonnet",
        effort: "FOUNDRY_AGENT_EFFORT_HIGH",
      }),
    ).toEqual({ effort: "FOUNDRY_AGENT_EFFORT_HIGH" });
    expect(
      offeredPick(claude, {
        model: "haiku",
        effort: "FOUNDRY_AGENT_EFFORT_HIGH",
      }),
    ).toEqual({ model: "haiku" });
    expect(
      offeredPick(claude, {
        model: "gone",
        effort: "FOUNDRY_AGENT_EFFORT_HIGH",
      }),
    ).toEqual({});
    // Claude's Low thinks: a pick. The OpenAI wires' Low is their default.
    expect(offeredPick(claude, { effort: "FOUNDRY_AGENT_EFFORT_LOW" })).toEqual(
      { effort: "FOUNDRY_AGENT_EFFORT_LOW" },
    );
    expect(offeredPick(openai, { effort: "FOUNDRY_AGENT_EFFORT_LOW" })).toEqual(
      {},
    );
    expect(
      offeredPick(openai, { effort: "FOUNDRY_AGENT_EFFORT_MEDIUM" }),
    ).toEqual({ effort: "FOUNDRY_AGENT_EFFORT_MEDIUM" });
  });

  it("names a model where no default is flagged, and takes no effort without one", () => {
    const helper: FounderChoices = {
      models: [
        { id: "a", label: "A", efforts: [...ALL], defaultEffort: "default" },
      ],
    };
    expect(
      offeredPick(helper, { model: "a", effort: "FOUNDRY_AGENT_EFFORT_HIGH" }),
    ).toEqual({ model: "a", effort: "FOUNDRY_AGENT_EFFORT_HIGH" });
    expect(
      offeredPick(helper, { effort: "FOUNDRY_AGENT_EFFORT_HIGH" }),
    ).toEqual({});
  });

  it("is a turn's as it echoes it", () => {
    expect(
      turnPick({ model: "haiku", effort: "FOUNDRY_AGENT_EFFORT_HIGH" }),
    ).toEqual({ model: "haiku", effort: "FOUNDRY_AGENT_EFFORT_HIGH" });
    expect(
      turnPick({ model: "", effort: "FOUNDRY_AGENT_EFFORT_UNSPECIFIED" }),
    ).toEqual({});
    expect(turnPick({})).toEqual({});
    expect(turnPick(undefined)).toEqual({});
  });

  it("is kept per workspace, read without trust, and falls back to the default when it is gone", () => {
    expect(pickKey("ws_1")).toBe("foundry.founder.pick.v1:ws_1");
    const kept = JSON.stringify({
      model: "haiku",
      effort: "FOUNDRY_AGENT_EFFORT_MEDIUM",
    });
    expect(parsePick(kept)).toEqual({
      model: "haiku",
      effort: "FOUNDRY_AGENT_EFFORT_MEDIUM",
    });
    // Haiku takes no effort now: the model stays.
    expect(offeredPick(claude, parsePick(kept))).toEqual({ model: "haiku" });
    // A model the setting stopped offering: the default.
    expect(offeredPick(openai, parsePick(kept))).toEqual({});
    for (const raw of [
      "",
      "not json",
      "null",
      "[]",
      '"haiku"',
      '{"model":3,"effort":"FOUNDRY_AGENT_EFFORT_ULTRA"}',
      '{"model":""}',
    ])
      expect(parsePick(raw)).toEqual({});
    expect(parsePick('{"effort":"FOUNDRY_AGENT_EFFORT_HIGH"}')).toEqual({
      effort: "FOUNDRY_AGENT_EFFORT_HIGH",
    });
  });
});

describe("modelVendor", () => {
  it("names a recorded model's maker by its name, when Foundry has a mark", () => {
    expect(modelVendor("claude-sonnet-5-5")).toBe("claude");
    expect(modelVendor("global.anthropic.claude-opus-5")).toBe("claude");
    expect(modelVendor("gpt-6")).toBe("openai");
    expect(modelVendor("o4-mini")).toBe("openai");
    expect(modelVendor("command-a")).toBe("cohere");
    expect(modelVendor("qwen3")).toBeUndefined();
    expect(modelVendor("")).toBeUndefined();
  });
});
