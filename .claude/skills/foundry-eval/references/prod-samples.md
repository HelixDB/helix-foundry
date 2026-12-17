# Cases from production usage

`foundry-evals sample <flow>` (`backend/evals/prodsample`, `cmd/foundry-evals/sample.go`) draws cases from how people use hosted Foundry, so a climb is measured on real messages, questions and versions beside the hand-written ones. Score the two apart: the tags say which is which.

## Flows

| Flow              | Reads                                                                                                                  | Gold                                                                                           | Writes                          |
| ----------------- | ---------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- | ------------------------------- |
| `titles`          | the first message of each person's Founder chat                                                                        | constructed by `titles.GoldFromMessage` (language, the message's topic words), else a person's | `cases.json` + `to-label.jsonl` |
| `founder-routing` | the same first messages, with the asker's role (restricted member: grantee) and the page, named as the worker names it | a person's: which first moves are right                                                        | `to-label.jsonl`                |
| `suggestions`     | each live ontology's current version, through the suggester's own store calls; versions that read the same count once  | none needed: the grade is by rule                                                              | `cases.json`                    |
| `ask-questions`   | Analyst questions (any origin), tagged `sample` or `own-data`                                                          | a person's key; the sample company's load never changes, so its keys stay right                | `to-label.jsonl`                |

Tags: `prod`, then `gold:constructed`, `gold:none-needed` or (after merging) `gold:human`, and what the row was (`sample`, `page`, `no-page`, `origin:web`…). Production's own answer (the title it wrote, how a question ended) may sit in a row's `context` for the labeller. It is never gold.

Not covered yet: the verifier and review advice. Their gold (people's approvals, rejections and name choices) is in MySQL, but the claim text and quotes are in each customer's Helix graph, so sampling them needs reads of customer tenants. Company research needs each site fetched again.

## Running a sample

Everything runs on a box ([ec2.md](ec2.md)) launched with a task instance profile that may read and write the bucket, beside `helix-dev-box-sccache` (the `ec2-dev-box` skill's Extra AWS access). Delete the role and profile after. Nothing is written on the laptop.

1. A read-only replica password, piped straight onto the box so it is never printed:

   ```bash
   pscale password create prod-backend main eval-sampler-$(date +%Y%m%d) --org helixdb --role reader --replica --ttl 2h --format json \
     | ssh $BOX 'umask 077; jq -r "\"\(.username):\(.plain_text)@tcp(\(.access_host_url):3306)/prod-backend?tls=true&parseTime=true\"" > ~/.sample_dsn'
   ```

2. On the box:

   ```bash
   go build -o /tmp/fe ./cmd/foundry-evals
   FOUNDRY_SAMPLE_DSN="$(cat ~/.sample_dsn)" /tmp/fe sample titles \
     --out s3://helix-foundry-eval-samples/$(date +%F) --since 2026-01-01 --seed $(date +%F) --limit 200 --per-workspace 3
   ```

   Defaults: `--exclude-domain helix-db.com` (Helix's staff, its subdomains too), 200 cases, 3 a workspace (so a heavy user doesn't make the sample theirs). The same seed over the same rows picks the same rows.

3. Afterwards, by the password's name (its id never left the box):

   ```bash
   id=$(pscale password list prod-backend main --org helixdb --format json \
     | jq -r --arg n "eval-sampler-$(date +%Y%m%d)" '.[] | select(.name==$n) | .id')
   pscale password delete prod-backend main "$id" --org helixdb --force
   ```

   Then `shred -u ~/.sample_dsn` and terminate the box.

The bucket `helix-foundry-eval-samples` (us-east-2) is private, KMS-encrypted, versioned and TLS-only. Each run writes `<date>/<flow>/{cases.json,to-label.jsonl,summary.json}`. `summary.json` holds counts only.

## Labelling

A person writes `labels.jsonl`, one `{"id": "...", "gold": {...}}` a line, in the eval's gold shape. Then:

```bash
/tmp/fe merge-labels founder-routing --to-label to-label.jsonl --labels labels.jsonl --out cases.json
```

It refuses a label for no row, a row labelled twice, and a file the eval doesn't load. Rows without a label are left out and counted. Labels are a person's: a model drafting them would put customer text in a prompt (Rules).

## Running the eval on them

On the box, copy `cases.json` down and run with `--cases cases.json --out ~/hc/<flow>/prod-<date>`. Its rows and traces hold customer text: never rsync that directory to the laptop (ec2.md's copy-back doesn't apply), push it to `s3://helix-foundry-eval-samples/<date>/<flow>/results/` and bring back only `summary.json`'s counts and scores. Report `prod` and hand-written cases apart, and `gold:constructed` apart from `gold:human`: constructed titles gold misses a right title that names the topic in other words.

## Rules

- What a sample writes is customer data: the bucket or the box only, never git, a prompt to another tool or an outside judge.
- Read through the reader role. The sampler reads in a read-only transaction whatever role it is given.
- Never sampled: deleted chats, users and ontologies, chats started in Slack (Helix deletes their text on a schedule people are told of), and Helix's staff. An agent key's question counts only in a workspace with a member outside Helix.
- `ask-questions` is for keys on the sample company's fixed load first. Own-data questions need that customer's load as it was when the question was asked.
