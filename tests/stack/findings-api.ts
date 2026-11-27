import { expect } from "@playwright/test";

// The REST API of a stack as its owner calls it, for the specs that drive decision discovery without the browser:
// the integration listener, which serves every route (the site's allowlist leaves out those a browser never calls),
// with the install's owner token.

export type Json = any;
export const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

const integration =
  process.env.FOUNDRY_INTEGRATION_URL || "http://localhost:8081";
const token = process.env.FOUNDRY_STACK_OWNER_TOKEN || "";

export const hasOwnerToken = () => token !== "";

export async function call(
  method: string,
  p: string,
  body?: Json,
): Promise<Json> {
  const res = await fetch(`${integration}${p}`, {
    method,
    headers: {
      authorization: `Bearer ${token}`,
      "content-type": "application/json",
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  expect(res.status, `${method} ${p}: ${text}`).toBeLessThan(300);
  return text ? JSON.parse(text) : {};
}

// until polls fn every 3 s until it returns a value, for at most `minutes`.
export async function until<T>(
  what: string,
  minutes: number,
  fn: () => Promise<T | undefined>,
): Promise<T> {
  const end = Date.now() + minutes * 60_000;
  for (;;) {
    const v = await fn();
    if (v !== undefined) return v;
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`);
    await sleep(3000);
  }
}

export const postgres = (host: string, db: string) => ({
  postgres: {
    host,
    port: 5432,
    database: db,
    user: db,
    password: db,
    disableTls: true,
  },
});

// A workspace's routes, and those of one of its ontologies.
export const foundry = (ws: string) => (p: string) =>
  `/v1/workspaces/${ws}/foundry${p}`;
