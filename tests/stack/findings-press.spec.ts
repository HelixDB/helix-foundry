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
// release's words (plan §14, V3). A shipped document replays only for the ontology of the sample it belongs to: beside
// the other sample's ontology, with no provider, the document is skipped (out of scope) and neither load fails.
//
// With FOUNDRY_STACK_MODELS=1 it only records: the model reads the documents, and the ids and hashes of what it read go
// to /out/findings-press/documents.json, from which scripts/sample-extractions.sh copies the saved extractions out of
// the stack's store into backend/sample/vc-extractions. That run is FOUNDRY_STACK_PRESS=1 alone.
//
// It runs in the whole suite too: each test deletes the ontologies it made and archives its goal, since a sample's
// ontology left in the workspace is what lets zz-integrations.spec.ts's upload of the Acme documents be accepted where
// it expects "No AI provider".

const models = !!process.env.FOUNDRY_STACK_MODELS;
const out = "/out/findings-press";
const path = (...p: string[]) => join(process.cwd(), ...p);

test.describe.configure({ mode: "serial" });
test.setTimeout(90 * 60_000);
test.skip(
  models && !process.env.FOUNDRY_STACK_PRESS,
  "set FOUNDRY_STACK_PRESS=1 to record the fund's extraction with a model",
);

// upload puts the files of a fixture directory into a set, as the site does: create, PUT to the presigned URL, complete.
async function upload(
  s: Sample,
  setId: string,
  dir: string,
  prefix: string,
  only = (_name: string) => true,
  limit = Infinity,
) {
  const uploaded: { id: string; name: string; sha256: string }[] = [];
  for (const name of readdirSync(path(dir))
    .filter(only)
    .sort()
    .slice(0, limit)) {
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

// ontologyOn is a sample on the stack's database of it, its version reading the set the documents go to (a new one
// unless setId names one), current.
async function ontologyOn(
  label: string,
  sample: "vc" | "acme",
  host: string,
  setId?: string,
) {
  const workspaceId = (await call("GET", "/v1/workspaces")).workspaces[0].id;
  const f = foundry(workspaceId);
  const connectorId = (
    await call("POST", f("/connectors"), {
      name: label,
      config: postgres(host, sample),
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
  const set =
    setId ??
    (
      await call("POST", f("/document-sets"), {
        name: `${label} ${s.ontologyId}`,
        description: "the memos and press",
      })
    ).set.id;
  const gen = (
    await call("POST", s.o(":generate"), {
      sample,
      connectorIds: [connectorId],
      documentSetIds: [set],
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
  return { s, setId: set as string };
}

// fund is the VC sample on the stack's fund database with its memos and press in the set its version reads.
async function fund(label: string) {
  const { s, setId } = await ontologyOn(label, "vc", "vc-db");
  const documents = [
    ...(await upload(s, setId, "tests/findings/vc/memos", "memo")),
    ...(await upload(s, setId, "tests/findings/vc/press", "press")),
  ];
  return { s, setId, documents };
}

// forget leaves the workspace as it was found: the goals archived, the ontology and the documents and set deleted. What
// it can't delete is left, so that a test's own failure is not hidden by it (zz-integrations.spec.ts fails on a
// sample's ontology left behind).
async function forget(
  s: Sample,
  setId: string,
  documentIds: string[],
  goalIds: string[] = [],
) {
  const quietly = (p: Promise<unknown>) => p.catch(() => undefined);
  for (const id of goalIds)
    await quietly(call("POST", s.o(`/goals/${id}:archive`), {}));
  await quietly(call("DELETE", s.o("")));
  for (const id of documentIds)
    await quietly(call("DELETE", s.f(`/documents/${id}`)));
  await quietly(call("DELETE", s.f(`/document-sets/${setId}`)));
}

test("the memos and press are read, and the hunt's lead cites a Press span", async () => {
  const { s, setId, documents } = await fund("Fund press");
  const goalIds: string[] = [];
  try {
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
    goalIds.push(goal.id);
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
  } finally {
    // a recording keeps what it read
    if (!models)
      await forget(
        s,
        setId,
        documents.map((d) => d.id),
        goalIds,
      );
  }
});

// A document of one sample beside the other sample's ontology, with no provider: it is refused until an ontology of its
// own sample is there, and then both ontologies read the one set, each skipping (out of scope) the other sample's
// documents and replaying its own, so neither load fails as not configured.
test("a sample's documents beside the other sample's ontology are skipped, not failed", async () => {
  test.skip(models, "no provider is the case");
  const acme = "backend/sample/acme";
  const markdown = (name: string) => name.endsWith(".md");
  const { s: vc, setId } = await ontologyOn("Mixed fund", "vc", "vc-db");
  let acmeOntology: Sample | undefined;
  const documentIds: string[] = [];
  try {
    // only the fund's ontology is there: the Acme document would need a model
    const [first] = readdirSync(path(acme)).filter(markdown).sort();
    const bytes = readFileSync(path(acme, first));
    const refused = await call("POST", vc.f("/documents"), {
      name: `acme-${first}`,
      mediaType: "text/markdown",
      sizeBytes: String(bytes.length),
      sha256: createHash("sha256").update(bytes).digest("hex"),
      clientToken: "press-mixed-refused",
      setId,
    });
    const put = await fetch(refused.upload.url, {
      method: refused.upload.method || "PUT",
      headers: refused.upload.headers ?? {},
      body: bytes,
    });
    expect(put.status).toBeLessThan(300);
    await expect(
      call("POST", vc.f(`/documents/${refused.document.id}:complete`), {}),
    ).rejects.toThrow(/AI_NOT_CONFIGURED|No AI provider/);
    await call("DELETE", vc.f(`/documents/${refused.document.id}`));

    // with an Acme ontology on the same set both samples' documents are accepted
    acmeOntology = (
      await ontologyOn("Mixed Acme", "acme", "acme-eval-db", setId)
    ).s;
    const own = [
      ...(await upload(acmeOntology, setId, acme, "acme", markdown, 3)),
      ...(await upload(
        vc,
        setId,
        "tests/findings/vc/memos",
        "memo",
        () => true,
        3,
      )),
      ...(await upload(
        vc,
        setId,
        "tests/findings/vc/press",
        "press",
        () => true,
        2,
      )),
    ];
    documentIds.push(...own.map((d) => d.id));
    const isAcme = (d: { name: string }) => d.name.startsWith("acme-");

    // each load ends, the other sample's documents out of scope and its own read at no cost
    for (const [ontology, mine] of [
      [vc, (d: { name: string }) => !isAcme(d)],
      [acmeOntology, isAcme],
    ] as const) {
      await loadVersion(ontology);
      for (const d of own) {
        const { document } = await call(
          "GET",
          ontology.o(`/documents/${d.id}`),
        );
        expect(
          document.extraction?.status,
          `${d.name} in ${ontology.ontologyId}`,
        ).toBe(mine(d) ? "extracted" : "out_of_scope");
        expect(Number(document.extraction?.usdMicros ?? 0), d.name).toBe(0);
      }
    }
  } finally {
    if (acmeOntology) await call("DELETE", acmeOntology.o("")).catch(() => {});
    await forget(vc, setId, documentIds);
  }
});
