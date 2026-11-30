import { afterEach, describe, expect, it, vi } from "vitest";

// The REST helper of the stack specs. A recording polls for hours: every call's body must be dropped once read.

afterEach(() => vi.unstubAllGlobals());

describe("call", () => {
  it("answers the JSON of a body of megabytes, again and again", async () => {
    const body = JSON.stringify({ findings: "x".repeat(3 << 20) });
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(body, { status: 200 })),
    );
    const { call } = await import("../stack/findings-api");
    for (let i = 0; i < 20; i++)
      expect((await call("GET", "/x")).findings.length).toBe(3 << 20);
  });
  it("answers {} for an empty body", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response("", { status: 200 })),
    );
    const { call } = await import("../stack/findings-api");
    expect(await call("DELETE", "/x")).toEqual({});
  });
  it("fails on a refusal with the method, the path, the status and the body", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response('{"message":"no"}', { status: 409 })),
    );
    const { call } = await import("../stack/findings-api");
    await expect(call("POST", "/y", {})).rejects.toThrow(
      'POST /y: 409 {"message":"no"}',
    );
  });
});
