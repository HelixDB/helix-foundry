# Target: document extraction + verifier

Engine paths (`crates/…`, `bench/…`) are the ontology repo at origin/ontology-v2-dev-3 (5e0712924, contract 4.40.0). `backend/…` is helix-foundry origin/dev. Method: `../build.md`, `../audit.md`; climbing: `../../../foundry-hillclimb/references/loop.md`, `../../../foundry-hillclimb/references/cost-latency.md`.

## 1. What it is

Per document (`crates/extraction/src/pipeline.rs`, module doc):

| Stage                 | What                                                                                                                                                                 | Model role      |
| --------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------- |
| Parse                 | sections of at most 4,000 B (`Config::default`, pipeline.rs:463)                                                                                                     | none            |
| Entity pass           | whole document (≤ 50,000 B a call), `ENTITY_SYSTEM`                                                                                                                  | extract         |
| Link + attribute pass | per section, ≤ 325 links a call; gleanings 0 by default                                                                                                              | extract         |
| Verify                | each claim scored 0–1, `VERIFY_SYSTEM`; context shown only past `verify::context_use`                                                                                | verify          |
| Contrast              | stage 2 of a calibrated cascade only (`CONTRAST_SYSTEM`)                                                                                                             | verify          |
| Resolve               | rungs (pipeline.rs module doc): identifiers (incl. own name), names (incl. alias), legal form, create, part of a name; adjudication off (`adjudication_auto: false`) | none by default |
| Commit                | one transaction into Helix; held claims become `FoundryReview` nodes (`low_confidence`, `unverified`, …)                                                             | none            |

- Prompts: `crates/extraction/src/prompt.rs`. Cuts: `crates/extraction/src/support.rs`.
- Served as gRPC `Extract`: `crates/agent-server/src/extract.rs` (meter at l.1064). With no certificate sent it verifies `Uncalibrated` (l.1896), which is production: Foundry sends no `certified_acceptance`.
- Foundry calls it from the graph worker: `backend/workers/foundry-graph-worker/run.go` `send()` (l.2092): `Limits{MaxUSD, DocumentsInFlight, MaxTextBytes}`, `Models: resolved.Extract()` (`backend/ai/agent.go:57`, roles `extract`/`verify`, `backend/ai/settings.go:178,180`).
- Saved work: every reply is an artifact per document (`crates/extraction/src/artifact.rs`), stored by `saveArtifact` (run.go:2577). `stage()` sends every artifact of the document back (run.go:2403-2427), so unchanged calls replay at $0.
- Hosted defaults: extract `claude-haiku-5-5`, verify `claude-sonnet-5-5` (helix-hyperscale origin/dev `backend/deploy/chart/helixsvc/config/prod.yaml:209-210`). BYO-key starting sets: `backend/ai/catalog.go:187` `Suggested()` (OpenAI: extract `gpt-6-luna`, verify `gpt-6.1-sol`).
- Caps per job/month: prod `max_job_usd` 10, `monthly_usd` 50 (prod.yaml:248-249); local 20 / 100, `documents_in_flight` 12 (`backend/cmd/foundry/foundry.yaml:131-136`).

## 2. Levers

| Lever                                   | Where                                                                                                                                                                                                                       | Version marker                                                                                                                                                                      | Cost of a change                                                |
| --------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------- |
| Link and verify prompts, context bounds | `LINK_SYSTEM`, `VERIFY_SYSTEM` (prompt.rs); `CONTEXT_GAP`, `CONTEXT_LABELLED`, `CONTEXT_LABELS`, `CONTEXT_LINE_BYTES`, `CONTEXT_TAIL_BYTES` (`crates/extraction/src/document.rs`; `CONTEXT_HEADER_BYTES` is not in the pin) | `PROMPT_VERSION` "9" (prompt.rs:30), pinned by `the_link_and_verify_instructions_are_pinned_to_the_prompt_version` to `3f0d294c6072e16c` (prompt.rs:1529-1547). Bump both together. | wide: §6                                                        |
| Entity prompt                           | `ENTITY_SYSTEM`                                                                                                                                                                                                             | not in the pin hash; any edit still re-asks every entity call (artifacts key the whole call)                                                                                        | re-asks entity calls                                            |
| Contrast call                           | `contrast_call`                                                                                                                                                                                                             | `CONTRAST_VERSION` "2" (prompt.rs:41), pin `7d82800fc7674061` (l.1596)                                                                                                              | recalibrates every pair; no effect on production (uncalibrated) |
| Section/link/gleaning config            | `Config::default` (pipeline.rs:463)                                                                                                                                                                                         | part of the artifact key (`artifact_key_asking`, pipeline.rs:2152-2207)                                                                                                             | re-extracts every document                                      |
| Model per role                          | hyperscale config; `Suggested()` for BYO keys                                                                                                                                                                               | model ids are in the artifact key                                                                                                                                                   | re-asks every call of that role                                 |
| `ACCEPT` 0.9 / `REVIEW` 0.6             | support.rs:62,70                                                                                                                                                                                                            | none; artifact key uses the literal `UNCALIBRATED_KEY` (support.rs:74), so saved scores replay                                                                                      | **not free**: below                                             |

**The cuts are not a free lever.**

- The verifier's scale is written around them: a stated claim scores 0.93 or more, "clear of the accept bar" (prompt.rs:526-528, `VERIFY_SYSTEM` l.601).
- E4 measures error at 0.9 per verifier model; certificates bucket scores by them (`crates/extraction/src/certificate.rs:142-145`); the site bands spot checks at 0.6–0.9 and batches only at Wilson lower bound ≥ 0.95 over ≥ 30 labels (`src/web/areas/reviews/advice.ts:165,167`).
- Moving one trades precision against review load. It needs E4 (or labels) per verifier, and the owner's precision gate (95% bound ≤ 10% error, 0 wrong-subject; `bench/RESULTS.md` l.5851).
- `UNCALIBRATED_KEY` is the literal `"Thresholds { accept: 0.9, review: 0.6 }"` (asserted at support.rs:422): moving `ACCEPT`/`REVIEW` leaves it; changing it re-keys every artifact.

What each lever stales or ships: §6.

## 3. Evals and how to run one case

All on the EC2 box (`../ec2.md`). No paid call without the user's yes. Build as `setup.sh` l.129 does: `cargo build -j 2 --release --bin extract --bin derive --bin agent-eval`.

| Eval                                                                                                                        | Measures                                                                                                  | Gold                                                     | Live?                                                     |
| --------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------- | -------------------------------------------------------- | --------------------------------------------------------- |
| `bench/` Re-DocRED / DWIE / BioRED                                                                                          | triple P/R/F1 at accepted, reviewable, candidates, +rules, +declared; verdicts by reason; latency; tokens | public gold (`bench/prepare.py`)                         | live, redb store makes reruns free                        |
| `agent-eval saved-load`                                                                                                     | counts: facts/values accepted, held, refuted; links by rung; reviews by reason; written                   | none (pair with labels)                                  | replay at $0; only changed calls asked within `--max-usd` |
| `recall-funnel` and `probe-routes` (`bench/routing-r2/gate.sh`; `recall-sample`/`recall-label` draw and label its sections) | routed recall by furthest stage, Wilson + section-clustered CIs                                           | model-made labels (`kit/labels.json`)                    | replay + capped paid steps                                |
| `agent-eval calibration` (E4)                                                                                               | verifier error at 0.9, FPR on negated/hedged/former/swap, per family                                      | construction (`bench/perturb.py`, `bench/e4_context.py`) | replay; `--record` paid                                   |
| `agent-eval certify-cells`                                                                                                  | per-cell precision certificate                                                                            | label files (Step 0 or spot checks)                      | offline                                                   |
| `agent-eval suite`                                                                                                          | every judged check vs baseline                                                                            | fixtures                                                 | replay                                                    |
| `layout_live` test                                                                                                          | 37 planted verifier claims; `ABLATE=1` per guard sentence                                                 | hand-planted                                             | live, under $1                                            |
| `foundry_review_labels`                                                                                                     | spot-check precision per band                                                                             | people (dev only)                                        | product data                                              |

**One gold-scored document (bench).**

```
python3 bench/prepare.py                       # writes bench/data/<ds>/ (gitignored); downloads to bench/.cache/
extract --ontology bench/data/redocred/ontology.toml --load load_01 \
  --extractor-model claude-haiku-5-5 --verifier-model claude-sonnet-5-5 \
  --responses r.redb --helix-url http://localhost:6969 bench/data/redocred/docs/<id>.txt > rep.jsonl
python3.11 -I bench/score.py --dataset bench/data/redocred --reports rep.jsonl --docs ids.txt --out m.json
```

- Fresh Helix per dataset: `ghcr.io/helixdb/helixdb:a29a8d4` (run.sh:34; `docker run` at l.57).
- Full runs: `RUN=… BUCKET=extraction-bench-20261015-d054c9 REGION=us-west-1 EXTRACTOR=claude-haiku-5-5 EXTRACTOR_EFFORT=high VERIFIER=claude-sonnet-5-5 VERIFIER_EFFORT=high DOCS=pilot bash bench/ec2/run.sh`, then `python3 bench/compare.py results/`. `RESUME=1` reruns failed docs. **run.sh l.87 omits the required `--load`: add it first.**
- Splits: `pilot.txt` (50, `Random(17)`), `heldout.txt` (rest), `full.txt` (prepare.py:262-265).

**One saved load (replay, $0).**

```
agent-eval saved-load <load-dir> --out <out>
agent-eval saved-load <load-dir> --out <out> --max-usd 2 \
  --extractor claude-haiku-5-5 --extractor-provider anthropic \
  --verifier claude-sonnet-5-5 --verifier-provider anthropic      # paid: only changed calls
```

- Load dir: `ontology.toml`, `mappings.toml`, `manifest.json` (tables as JSONL, documents with artifact paths) (`crates/eval/src/saved.rs` module doc).
- Without `--max-usd` a document needing a new call fails (listed, never silent).
- `--decisions F [--in-place]`, `--release-held` test settling.
- Saved defaults: `--saved-extractor anthropic/claude-haiku-5-5@high`, `--saved-verifier anthropic/claude-sonnet-5-5@high`.

**Recall funnel.** `STEP=base|probe|r2|ceiling|control|report bash bench/routing-r2/gate.sh` from a dir holding the kit (`s3://extraction-bench-20261015-d054c9/results/routing-ceiling/work.tgz`: `loads/`, `kit/`, `ceil-dc/`). It uses `/mnt/nvme/target/release/agent-eval` (`BIN`) and `~/bench.env`.

**E4.** `python3 -I bench/e3_tapes.py fetch --tapes crates/eval/tapes/e4` (pin `crates/eval/tapes/e4.pin.json`), then `agent-eval calibration`. Record: `--record --pair sonnet|sol --max-usd X` (`sonnet` is Sonnet then Opus, `crates/eval/src/calibration.rs:827`).

**Suite.** `agent-eval suite --baseline crates/eval/baseline/p0.json --phase LegalForm` (the shipped phase, `crates/eval/tests/suite.rs:18`); Helix: `--store helix --helix-url … --baseline crates/eval/baseline/p0-helix.json`.

**Certify.** `agent-eval certify-cells --labels L.jsonl --ontology-version V --verifier anthropic/claude-sonnet-5-5@high --prompt-version 9 --out DIR`. Real-label check: `FACTS_LABELS=path cargo test -j 2 -p eval --lib real_labels_are_counted_once_and_judged_as_reported -- --ignored`.

**Planted verifier claims.** `ANTHROPIC_API_KEY=… EXTRACTOR_MODEL=claude-haiku-5-5 ABLATE=1 cargo test -j 2 -p extraction --test layout_live -- --ignored --nocapture` (`VERIFIER_MODEL` default `claude-sonnet-5-5`).

**No-model graph build.** `cargo test -j 2 -p eval --test gold` (`eval::fake::Gold` over `crates/eval/fixtures/gold`): resolution and commit only, no prompts.

**Adapter.** None maps extraction output yet (`../../../foundry-hillclimb/scripts/adapters/` has `agent-eval-ask`, `agent-eval-run`, `ask-quality`, `documents-live`, `findings-eval`, `voice-eval`, on `lib.mjs`). `score.py` writes run-level metrics only, so a per-document row needs per-doc triple counts: write `extraction-bench.mjs` on `lib.mjs` if a climb needs rows; else treat each full run as one sample and repeat runs.

## 4. Ground truth and contamination

| Source                       | Trap                                                                                                                                                                                                                                                                  |
| ---------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Public gold                  | Recall-limited: 28% of 40 sampled "wrong" facts were right, 20% boundary-only (RESULTS l.58-59). Wikipedia/news/PubMed text is likely in pretraining (estimate, unmeasured).                                                                                          |
| Pilot                        | Tuned on: held-out scores 0.03–0.12 below pilot (l.61-62); a held-out baseline (~$8, estimate) was never run. Report held-out.                                                                                                                                        |
| E4 / layout_live             | By construction, but some documents follow the prompts' own examples (layout_live.rs:3-5): they show instructions are followed, not that they generalise. Don't copy an eval document into a prompt.                                                                  |
| Step 0 labels, recall labels | Model-made (two labellers + adjudicator). Check the labellers aren't the verifier's family. Hold customer text: S3 only, never in a prompt to an outside tool.                                                                                                        |
| Saved loads                  | Customer text; never committed (saved.rs:37). Kit artifacts predate prompt 9, so `base` re-asks link/verify calls (gate.sh:11-12).                                                                                                                                    |
| `foundry_review_labels`      | Dev only (walkthrough not in prod). Random draws of held/decided cards and quotes, not all claims. `FoundryReviewPrecision` counts each place's first random label (`backend/store/foundry_review_cards.go:913`). No export tool: read-only SQL (pscale reader role). |

## 5. Cost per run and noise floor

| Run                                                          | Cost                                                                                                                                        | Source                       |
| ------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------- |
| Bench, Haiku high + GPT-6.1 Sol verifier (not hosted's pair) | ≈ $0.01/doc; Re-DocRED 500 $6.67, DWIE 100 $1.03, BioRED 100 $0.90; verifier 62% of spend; p50 22–29 s/doc; 13.6–16 docs/min at 8 in flight | RESULTS l.12, 54-56, 148-149 |
| Opus 5.5 high extractor                                      | $17.32 vs $1.43 per 150 pilot docs, +0.05 F1                                                                                                | l.101-109                    |
| Prompt 9 replay, 836 saved docs, Haiku + Sonnet              | $8.80 (≈ $0.0105/doc; entity calls replayed), reruns $0                                                                                     | l.5858                       |
| Recall gate `base`                                           | ~$8 (script's estimate)                                                                                                                     | gate.sh:11                   |
| E4 context batches, Sonnet stage 1                           | $0.75                                                                                                                                       | l.5857                       |
| Claim-set A/B, 110 claims × 5 repeats                        | $1.90                                                                                                                                       | l.5348                       |
| `layout_live` incl. ablation                                 | under $1                                                                                                                                    | layout_live.rs:25-26         |
| Saved-load replay, unchanged calls                           | $0                                                                                                                                          | saved.rs                     |
| Production per document                                      | `foundry_document_extractions.usd_micros`                                                                                                   | migration 20261020000000:196 |

**Noise.**

- F1 repeat runs: ±0.006 Re-DocRED/DWIE, ±0.05 BioRED (l.61-62).
- Two runs with fresh caches: mean F1 0.377 vs 0.393 (l.142): a build floor about 0.016.
- Verifier: 9–18 of 110 claims change between repeats; adding claims to a batch flipped 16 majority verdicts (l.5348). Verifier A/Bs need ≥ 5 repeats per arm.
- Floor math and the Step 0.5 proofs: `loop.md`.

## 6. What a change stales or ships

**A `PROMPT_VERSION` bump:**

- Changes every document's artifact key: in production the next load of each ontology re-reads every document. Only calls whose bytes are unchanged (e.g. the entity pass) replay free; link and verify calls are paid again (836 docs ≈ $8.80).
- Stales calibration files (both are prompt 8: `crates/extraction/calibration/*.json`; `current()` is calibration.rs:428) and certificates.
- Stales E3, E4 main, E5 cascade, E2 live and E7 tapes: `eval --test chaos` and `--test suite` go red until re-recorded (RESULTS l.5890-5895; at prompt 9 the owner dropped them).

**A model change** re-asks every call of that role (keyed by model id). **A config change** re-extracts every document. **A cut change** changes what is written on the next commit, not what is asked.

**Ships:**

- `ontology-agent` image.
- Hosted: `ontologyAgent.image` in helix-hyperscale `backend/deploy/chart/helixsvc/values/{dev,prod}.yaml`.
- Local: `FOUNDRY_AGENT_IMAGE` in `local/compose.yaml:34`.
- A contract change also needs Foundry's `ContractVersion` equal (`../audit.md`, Environment).

**Build variance for Ask.** Ask reads the load extraction built. An extraction change moves Ask scores through the graph. Rebuild K times and measure Ask on each before you credit or blame a prompt (`loop.md` Step 0.5, "Build variance"; `../audit.md` §5).

## 7. Gotchas

- **`extract` defaults:**
  - The extractor default is `llm::DEFAULT_MODEL` = `claude-opus-5-5` (extract.rs:67; `crates/llm/src/anthropic.rs:24`), not Haiku: pass `--extractor-model`.
  - It is Anthropic only (extract.rs:14), so RESULTS' Sol-verifier numbers can't be rerun with it.
- **`agent-eval` provider defaults:** `--verifier-provider` defaults to **openai** (the `Extraction` args in `crates/eval/src/bin/agent-eval.rs`). Pass `--verifier-provider anthropic` for Sonnet, as gate.sh does.
- **Bench vs production:** RESULTS' bench used October prompts and the Sol verifier. Production is Haiku + Sonnet at prompt 9. The Sol key has expired (l.5857, 5892).
- **Old bench checkout** (local only: an Oct 16 `ontology-extraction-bench` worktree on the user's laptop) is stale. Its `extract` has no `--load` and its Helix is v0.0.12. Use dev's `bench/`.
- **`bench/ec2` vs the helix-dev-box template:**

  |          | `bench/ec2/setup.sh`                                                     | helix-dev-box (`../ec2.md`)                                     |
  | -------- | ------------------------------------------------------------------------ | --------------------------------------------------------------- |
  | OS, user | Amazon Linux 2023, `ec2-user`, `dnf`                                     | Ubuntu, `ubuntu`                                                |
  | Disk     | NVMe instance storage at `/mnt/nvme` (needs an NVMe type, m6id-class)    | 100 GB disk, `/home/ubuntu/work/<repo>` (`c8gd`/`i8g` for NVMe) |
  | Source   | `/mnt/nvme/src` from `source.tar.gz` in S3                               | rsync to `/home/ubuntu/work/ontology`                           |
  | Binaries | `/mnt/nvme/target/release/{extract,agent-eval,derive}`                   | `target/release/…` in the checkout, sccache                     |
  | Keys     | `~/bench.env`                                                            | `request_secret` (file)                                         |
  | Arch     | `linux/$ARCH`; the documented image build is `linux/amd64` (setup.sh:18) | c8g, arm64                                                      |
  - Don't run `setup.sh` verbatim on the dev box. Set `SRC`, `OUT`, `DERIVE`, `RESPONSES` and the `extract` path in a copy of `run.sh`, or override `BIN` for gate.sh.
  - The box's role reads only the build-cache bucket, so the bench bucket (us-west-1) needs a task role with `helix-dev-box-sccache` attached (ec2-dev-box skill, "Extra AWS access"). Unverified: that `ghcr.io/helixdb/helixdb:a29a8d4` has an arm64 build (setup.sh can build Helix for `linux/$ARCH`, l.126).
  - Timings on arm64 aren't comparable with RESULTS' m6id.2xlarge.

- **Tapes:** a replay missing a response reports "stale", not a model failure. Response stores (redb) key JSON calls on model + system + user + schema.
- **Verifier batches:** a claim's score depends on the other claims in its call. Compare claim-set changes with repeats, never one run.
- **No export tool:** nothing exports a live Foundry load as a saved-load dir. Artifacts sit under `document.ArtifactKey(workspace, doc, key)` in the documents bucket; how the kit's loads were exported is undocumented.
- **Memory store:** `saved-load` replays into a memory store, not Helix. Confirm a commit-path change on Helix (`suite --store helix`).
- **Review advice** is a separate verify-model call (`backend/reviewadvice`); its target file is [review-advice.md](review-advice.md).
