import { expect, test } from "@playwright/test";
import { createHash } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  call,
  findingsRun,
  foundry,
  type Json,
  loadVersion,
  postgres,
  type Sample,
  syncConnector,
  until,
} from "./findings-api";

// The VC fund's memos and press read from the extraction the sample ships (backend/sample/vc-extractions), with no AI
// provider: the press properties exist and the lead of the company whose round only a press release states cites that
// release's words (plan §14, V3).
//
// With FOUNDRY_STACK_MODELS=1 it only records: the model reads the documents, and the ids and hashes of what it read go
// to /out/findings-press/documents.json, from which scripts/sample-extractions.sh copies the saved extractions out of
// the stack's store into backend/sample/vc-extractions.

//
// It runs alone on a fresh stack (FOUNDRY_STACK_PRESS=1). With no provider a sample's document is accepted while a live
// ontology of the workspace is a sample's, and an ontology that is not skips it; the fund's ontology left in the
// workspace would make zz-integrations.spec.ts's upload of the Acme documents (which it expects refused for want of
// a provider) accepted, so the spec does not run in the whole suite's flow.

const models = !!process.env.FOUNDRY_STACK_MODELS;
const out = "/out/findings-press";
const path = (...p: string[]) => join(process.cwd(), ...p);

test.describe.configure({ mode: "serial" });
test.setTimeout(90 * 60_000);
test.skip(
  !process.env.FOUNDRY_STACK_PRESS,
  "set FOUNDRY_STACK_PRESS=1: the spec runs on a stack of its own (the fund's sample stays in the workspace)",
);

// upload puts the files of a fixture directory into a set, as the site does: create, PUT to the presigned URL, complete.
async function upload(s: Sample, setId: string, dir: string, prefix: string) {
  const uploaded: { id: string; name: string; sha256: string }[] = [];
  for (const name of readdirSync(path(dir)).sort()) {
    const bytes = readFileSync(path(dir, name));
    const file = `${prefix}-${name}`;
    const sha256 = createHash("sha256").update(bytes).digest("hex");
    const created = await call("POST", s.f("/documents"), {
      name: file,
      mediaType: "text/markdown",
      sizeBytes: String(bytes.length),
      sha256,
      clientToken: `press-${createHash("sha256").update(file).digest("hex").slice(0, 40)}`,
      setId,
    });
    if (!created.upload) continue;
    const put = await fetch(created.upload.url, {
      method: created.upload.method || "PUT",
      headers: created.upload.headers ?? {},
      body: bytes,
    });
    expect(put.status, `PUT ${file}`).toBeLessThan(300);
    await call("POST", s.f(`/documents/${created.document.id}:complete`), {});
    uploaded.push({ id: created.document.id, name: file, sha256 });
  }
  return uploaded;
}

// fund is the VC sample on the stack's fund database, its version reading the set the memos and press go to, current.
async function fund(label: string) {
  const workspaceId = (await call("GET", "/v1/workspaces")).workspaces[0].id;
  const f = foundry(workspaceId);
  const connectorId = (
    await call("POST", f("/connectors"), {
      name: label,
      config: postgres("vc-db", "vc"),
    })
  ).connector.id;
  const s: Sample = {
    workspaceId,
    ontologyId: "",
    connectorId,
    versionId: "",
    f,
    o: f,
  };
  await syncConnector(s);
  const project =
    ((await call("GET", `/v1/projects?workspaceId=${workspaceId}`)).projects ??
      [])[0] ??
    (await call("POST", "/v1/projects", {
      workspaceId,
      slug: "findings",
      displayName: "Findings",
    }));
  const slug = `press-${Math.random().toString(36).slice(2, 8)}`;
  const tenant = (
    await call("POST", "/v1/tenants", {
      projectId: project.id,
      name: slug,
      slug,
    })
  ).tenant;
  const ont = await call("POST", f("/ontologies"), {
    name: label,
    tenantId: tenant.id,
    clientToken: `stack-${slug}`,
  });
  s.ontologyId = (ont.ontology ?? ont).id;
  s.o = (p: string) => f(`/ontologies/${s.ontologyId}${p}`);
  const set = (
    await call("POST", f("/document-sets"), {
      name: `${label} ${s.ontologyId}`,
      description: "the fund's memos and press",
    })
  ).set;
  const gen = (
    await call("POST", s.o(":generate"), {
      sample: "vc",
      connectorIds: [connectorId],
      documentSetIds: [set.id],
      goal: "the fund's missed deals",
    })
  ).generation;
  s.versionId = await until("the sample's draft", 10, async () => {
    const now = (await call("GET", s.o(`/generations/${gen.id}`))).generation;
    if (now.status === "ONTOLOGY_GENERATION_STATUS_FAILED")
      throw new Error(`the draft failed: ${now.error}`);
    return now.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED"
      ? now.resultVersionId
      : undefined;
  });
  await call("POST", s.o(":set-current"), {
    versionId: s.versionId,
    expectedCurrentVersionId: "",
  });
  const documents = [
    ...(await upload(s, set.id, "tests/findings/vc/memos", "memo")),
    ...(await upload(s, set.id, "tests/findings/vc/press", "press")),
  ];
  return { s, documents };
}

test("the memos and press are read, and the hunt's lead cites a Press span", async () => {
  const { s, documents } = await fund("Fund press");
  const loadId = await loadVersion(s);
  if (models) {
    mkdirSync(out, { recursive: true });
    writeFileSync(
      join(out, "documents.json"),
      JSON.stringify({ workspaceId: s.workspaceId, documents }, null, 1),
    );
    return;
  }
  // The shipped recording still replays against this build's prompts and the sample's draft: a call it lacks would end
  // the load as not configured, and every document is read at no cost.
  for (const d of documents) {
    const { document } = await call("GET", s.o(`/documents/${d.id}`));
    expect(document.extraction?.status, d.name).toBe("extracted");
    expect(Number(document.extraction?.usdMicros ?? 0), d.name).toBe(0);
  }
  const planted = JSON.parse(
    readFileSync(path("tests/findings/vc/planted.json"), "utf8"),
  );
  const hunt = readFileSync(path("tests/findings/vc/hunt.json"), "utf8");
  const { goal } = await call("POST", s.o("/goals"), {
    text: "Devtools seed and Series A companies in the EU we passed on, let go cold or knew of and never met, that later raised",
    hunt: { criteriaJson: hunt },
  });
  await findingsRun(s, loadId);
  await call("POST", s.o("/findings:discover"), { goalId: goal.id }).catch(
    () => undefined,
  );
  const v3 = (planted.leads as Json[]).find(
    (l) => l.success_source === "press",
  );
  expect(
    v3,
    "planted.json plants a lead only a press release states",
  ).toBeTruthy();
  const lead = await until(
    "the lead only a press release states",
    60,
    async () => {
      const r = await call(
        "GET",
        s.o("/findings?kind=FOUNDRY_FINDING_KIND_LEAD&pageSize=200"),
      );
      return ((r.findings ?? []) as Json[]).find((x) => {
        const label = `${x.lead?.subject?.id} ${x.lead?.subject?.label}`;
        return (
          (v3.company_ids as string[]).some((id) => label.includes(id)) ||
          label.includes(v3.name)
        );
      });
    },
  );
  // the list carries no proof: the finding does
  const { finding } = await call("GET", s.o(`/findings/${lead.fingerprint}`));
  const proof = JSON.parse(finding.proof.json);
  const cite = proof.evidence.find((e: Json) => e.id === "cite");
  expect(cite, "the lead's proof holds a cite").toBeTruthy();
  const quotes = (cite.answer.items as Json[]).filter(
    (i) => i.kind === "quote",
  );
  expect(quotes.length, "the cite is a document's span").toBeGreaterThan(0);
  expect(quotes[0].quote).toContain("2025-01-15");
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, "lead.json"), JSON.stringify(finding, null, 1));
});
