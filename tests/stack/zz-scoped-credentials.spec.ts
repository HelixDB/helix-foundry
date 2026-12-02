import { createHash, randomUUID } from "node:crypto";
import { expect, test } from "@playwright/test";

test.use({ trace: "off" });

test("local service credentials expose only their granted document sets", async ({
  request,
}) => {
  const token = process.env.FOUNDRY_STACK_OWNER_TOKEN;
  test.skip(!token, "requires the disposable local stack's owner token");
  const base = process.env.FOUNDRY_INTEGRATION_URL || "http://localhost:8081";
  const owner = { Authorization: `Bearer ${token}` };
  const workspace = await request.post(`${base}/v1/workspaces`, {
    headers: owner,
    data: {
      slug: `scoped-${randomUUID()}`,
      displayName: "Scoped test",
      region: "local",
    },
  });
  expect(workspace.status()).toBe(200);
  const root = `${base}/v1/workspaces/${(await workspace.json()).id}`;
  const made = await request.post(`${root}/service-credentials`, {
    headers: owner,
    data: {
      name: "Read-only test",
      expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
    },
  });
  expect(made.status()).toBe(200);
  expect(made.headers()["cache-control"]).toBe("no-store");
  const credential = await made.json();
  const key = { Authorization: `Bearer ${credential.token}` };
  const docs: string[] = [];
  const sets: string[] = [];
  for (let i = 0; i < 2; i++) {
    const set = await request.post(`${root}/foundry/document-sets`, {
      headers: owner,
      data: { name: `Set ${i}` },
    });
    expect(set.status()).toBe(200);
    sets.push((await set.json()).set.id);
    const text = `${i}`;
    const document = await request.post(`${root}/foundry/documents`, {
      headers: owner,
      data: {
        name: `file-${i}.md`,
        mediaType: "text/markdown",
        sizeBytes: "1",
        sha256: createHash("sha256").update(text).digest("hex"),
        clientToken: randomUUID(),
        setId: sets[i],
      },
    });
    expect(document.status()).toBe(200);
    docs.push((await document.json()).document.id);
  }
  const ids = new URLSearchParams(docs.map((id) => ["ids", id]));
  const list = async () => {
    const response = await request.get(`${root}/foundry/documents?${ids}`, {
      headers: key,
    });
    expect(response.status()).toBe(200);
    return (await response.json()).documents || [];
  };
  expect(await list()).toHaveLength(0);
  const grants = {
    principal: {
      kind: "KIND_SERVICE_CREDENTIAL",
      id: credential.credential.id,
    },
    targets: [{ kind: "KIND_DOCUMENT_SET", documentSetId: sets[0] }],
    workflows: false,
  };
  expect(
    (
      await request.put(`${root}/foundry/access/grants`, {
        headers: owner,
        data: grants,
      })
    ).status(),
  ).toBe(200);
  expect((await list()).map((doc: { id: string }) => doc.id)).toEqual([
    docs[0],
  ]);
  expect(
    (
      await request.get(`${root}/foundry/documents/${docs[1]}:content`, {
        headers: key,
      })
    ).status(),
  ).toBe(404);
  expect(
    (
      await request.put(`${root}/foundry/access/grants`, {
        headers: key,
        data: grants,
      })
    ).status(),
  ).toBe(403);
  expect(
    (
      await request.get(`${root}/service-credentials`, { headers: key })
    ).status(),
  ).toBe(403);
  const tools = await request.post(`${base}/mcp`, {
    headers: { ...key, Accept: "application/json, text/event-stream" },
    data: { jsonrpc: "2.0", id: 1, method: "tools/list", params: {} },
  });
  expect(tools.status()).toBe(200);
  const names = (await tools.json()).result.tools.map(
    (tool: { name: string }) => tool.name,
  );
  expect(names).toContain("helix_foundry_ask");
  expect(names).not.toContain("helix_foundry_prepare_operation");
  expect(names).not.toContain("helix_list_workspaces");
  expect(
    (
      await request.put(`${root}/foundry/access/grants`, {
        headers: owner,
        data: { ...grants, targets: [] },
      })
    ).status(),
  ).toBe(200);
  expect(await list()).toHaveLength(0);
  expect(
    (
      await request.delete(
        `${root}/service-credentials/${credential.credential.id}`,
        { headers: owner },
      )
    ).status(),
  ).toBe(200);
  expect(
    (
      await request.get(`${root}/foundry/documents?${ids}`, { headers: key })
    ).status(),
  ).toBe(401);
  const listed = await request.get(`${root}/service-credentials`, {
    headers: owner,
  });
  expect(listed.status()).toBe(200);
  expect(listed.headers()["cache-control"]).toBe("no-store");
  const saved = await listed.json();
  expect(saved.credentials[0].revokedAt).toBeTruthy();
  expect(JSON.stringify(saved)).not.toContain(credential.token);
});
