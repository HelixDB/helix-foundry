import { readFileSync, writeFileSync, existsSync } from "node:fs";
import { pathToFileURL } from "node:url";
import { compileTemplate, matchTemplate } from "../src/shared/route-template";
import type { HttpMethod } from "../src/shared/route-template";
import { routes } from "../mock/routes";
import { config, db, resetState } from "../mock/state";

// pnpm tsx scripts/findings-answers.ts [--check]
//
// The mock graph's answers to the reads the findings goldens are built over,
// written to backend/findings/testdata/mock/answers.json: every query of
// every measure the engine planned for the mock's contracts bundle
// (measures.json), on two loads of Customer contracts' version 3 (Stripe's
// customers and invoices), and the reads the hunt and decision cases name
// (reads.json). The base load is the seeded rows; the next holds 25 invoices
// more (the mock's `laterInvoices` knob), as a run a week later reads. With
// --check nothing is written: a stale file fails, as CI wants.

const root = new URL("../", import.meta.url);
const path = (p: string) => new URL(p, root);
const dir = "backend/findings/testdata/mock/";

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
async function call(method: HttpMethod, route: string, body?: unknown) {
  const url = new URL(route, "http://mock");
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, url.pathname);
    if (!params) continue;
    const reply = await r.handle({
      method,
      path: url.pathname,
      params,
      query: url.searchParams,
      body,
      principal: { user: db.users.get("usr_ada")!, sessionId: "s" },
    });
    return reply as { status: number; body: any };
  }
  throw new Error(`no mock route for ${method} ${route}`);
}

const O = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts";
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/** Starts a load of version 3 and waits for it to be ready and current. */
async function load(clientToken: string): Promise<string> {
  const started = await call("POST", `${O}/loads`, {
    versionId: "ver_seed_3",
    clientToken,
  });
  if (started.status !== 200) throw new Error(JSON.stringify(started.body));
  const id = started.body.load.id as string;
  for (let i = 0; i < 200; i++) {
    const l = (await call("GET", `${O}/loads/${id}`)).body.load;
    if (l.status === "ready" && l.current) return id;
    if (l.status === "failed") throw new Error(`load ${id} failed`);
    await sleep(25);
  }
  throw new Error(`load ${id} did not become ready`);
}

type Read = Record<string, unknown>;
/** Reads in batches the engine takes, in order; each read's outcome. */
async function answers(loadId: string, reads: Read[]) {
  const out: { read: Read; outcome: unknown }[] = [];
  for (let i = 0; i < reads.length; i += 20) {
    const batch = reads.slice(i, i + 20);
    const r = await call("POST", `${O}/loads/${loadId}:read`, {
      readsJson: JSON.stringify(batch),
    });
    if (!r.body?.resultJson) throw new Error(JSON.stringify(r.body));
    const results = JSON.parse(r.body.resultJson).results as unknown[];
    batch.forEach((read, k) => out.push({ read, outcome: results[k] }));
  }
  return out;
}

/** The text of answers.json: the mock graph's answers, from measures.json and reads.json. */
export async function answersText(): Promise<string> {
  const plans = JSON.parse(
    readFileSync(path(`${dir}measures.json`), "utf8"),
  ) as { days: Record<string, { measures: { query: Read; more: Read[] }[] }> };
  const extraFile = path(`${dir}reads.json`);
  const extra: Read[] = existsSync(extraFile)
    ? JSON.parse(readFileSync(extraFile, "utf8")).reads.map(
        (r: { read: Read }) => r.read,
      )
    : [];
  resetState();
  Object.assign(config, { loadStepMs: 1 });
  const days = Object.keys(plans.days).sort();
  const states: Record<string, unknown> = {};
  for (const [i, name] of ["base", "shift"].entries()) {
    if (i === 1) Object.assign(config, { laterInvoices: 25 });
    const loadId = await load(`golden-${name}`);
    const day = days[i]!;
    const reads: Read[] = [
      ...plans.days[day]!.measures.flatMap((m) => [
        { query: m.query },
        ...m.more.map((q) => ({ query: q })),
      ]),
      ...extra,
    ];
    states[name] = { asked_on: day, reads: await answers(loadId, reads) };
  }
  return (
    JSON.stringify(
      {
        about:
          "The mock graph's answers (pnpm tsx scripts/findings-answers.ts): every query of every planned measure, and the reads of reads.json, on the base load of Customer contracts' version 3 and on the next one, which holds 25 invoices more. `outcome` is the read's result as the Read route gives it: {ok} or {error}.",
        states,
      },
      null,
      1,
    ) + "\n"
  );
}

async function main() {
  const check = process.argv.includes("--check");
  const text = await answersText();
  const file = path(`${dir}answers.json`);
  if (check) {
    if (!existsSync(file) || readFileSync(file, "utf8") !== text) {
      console.error(
        "backend/findings/testdata/mock/answers.json is stale: run `pnpm tsx scripts/findings-answers.ts`",
      );
      process.exit(1);
    }
    return;
  }
  writeFileSync(file, text);
}

// Run as a script, not when a test imports answersText.
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href)
  main().then(
    () => process.exit(0),
    (e) => {
      console.error(e);
      process.exit(1);
    },
  );
