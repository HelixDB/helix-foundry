import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import type { IncomingMessage, ServerResponse } from "node:http";
import { Readable } from "node:stream";
import { expect, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { MockReply } from "../../../mock/http";
import { routes } from "../../../mock/routes";
import { handleDocumentUpload } from "../../../mock/routes/documents";
import { config, db } from "../../../mock/state";

// Calls the mock's routes as the app does, as one of its seeded users, and
// loads Customer contracts' version 3 for the reads and findings tests.

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
export type Reply = MockReply & { body: any };
export async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<Reply> {
  const url = new URL(path, "http://mock");
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, url.pathname);
    if (!params) continue;
    return (await r.handle({
      method,
      path: url.pathname,
      params,
      query: url.searchParams,
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    })) as Reply;
  }
  throw new Error(`no mock route for ${method} ${path}`);
}

export const F = "/v1/workspaces/ws_acme/foundry",
  O = `${F}/ontologies/ont_acme_contracts`;
export const eve = (m: HttpMethod, p: string, b?: unknown) =>
  call(m, p, b, "usr_eve");
export const knob = (k: Record<string, unknown>) => Object.assign(config, k);

const CONTRACT = readFileSync(
  new URL("../../../mock/fixtures/contract.md", import.meta.url),
);

/** Uploads the seeded contract into General through its presigned PUT. */
export async function uploadContract(): Promise<string> {
  const sha = createHash("sha256").update(CONTRACT).digest("hex");
  const { document, upload } = (
    await call("POST", `${F}/documents`, {
      name: "contract.md",
      mediaType: "text/markdown",
      sizeBytes: String(CONTRACT.length),
      sha256: sha,
      clientToken: "c",
      setId: "set_acme_general",
    })
  ).body;
  const req = Object.assign(Readable.from([CONTRACT]), {
    method: "PUT",
    headers: Object.fromEntries(
      Object.entries(upload.headers as Record<string, string>).map(([k, v]) => [
        k.toLowerCase(),
        v,
      ]),
    ),
  }) as unknown as IncomingMessage;
  const res = {
    setHeader: () => res,
    writeHead: () => res,
    end: () => undefined,
  } as unknown as ServerResponse;
  await handleDocumentUpload(req, res, new URL(upload.url));
  await call("POST", `${F}/documents/${document.id}:complete`, {});
  return document.id as string;
}

/** Customer contracts' version 3 loaded and current, with the contract when asked; the load's id. */
export async function loaded(withContract = false): Promise<string> {
  knob({ loadStepMs: 50 });
  if (withContract) await uploadContract();
  const load = (
    await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "l",
    })
  ).body.load;
  vi.setSystemTime(Date.now() + 10_000);
  expect((await call("GET", `${O}/loads/${load.id}`)).body.load).toMatchObject({
    status: "ready",
    current: true,
  });
  return load.id as string;
}

/** The results of reads of the current load, as the caller (Eve is a partial grantee). */
export async function reads(
  load: string,
  items: unknown[],
  userId = "usr_ada",
): Promise<any[]> {
  const r = await call(
    "POST",
    `${O}/loads/${load}:read`,
    { readsJson: JSON.stringify(items) },
    userId,
  );
  if (!r.body?.resultJson) throw new Error(JSON.stringify(r.body));
  return JSON.parse(r.body.resultJson).results;
}

/** Gives Eve (restricted) exactly these sources. */
export const grantEve = (targets: unknown[]) =>
  call("PUT", `${F}/access/grants`, {
    principal: { kind: "KIND_USER", id: "usr_eve" },
    targets,
  });
export const customersTable = {
  kind: "KIND_TABLE",
  connectorId: "conn_acme_stripe",
  table: "customers",
};
export const invoicesTable = {
  kind: "KIND_TABLE",
  connectorId: "conn_acme_stripe",
  table: "invoices",
};
export const generalSet = {
  kind: "KIND_DOCUMENT_SET",
  documentSetId: "set_acme_general",
};
export const stripeConnector = {
  kind: "KIND_CONNECTOR",
  connectorId: "conn_acme_stripe",
};
