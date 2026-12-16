# Run Foundry evals on EC2

Every build, test and eval run happens on a box from the user's `ec2-dev-box` skill (`~/.claude-5/skills/ec2-dev-box/SKILL.md`). Never the laptop. This file is the Foundry runbook on top of it. Method lives in `build.md`, `audit.md` and `../../foundry-hillclimb/references/loop.md`: don't repeat it here.

## Rules

- Template `helix-dev-box`, us-east-2, spot, `c8g.2xlarge` (8 vCPU arm64, Ubuntu 24.04). No other launch path; no on-demand without the user's yes.
- Code at `/home/ubuntu/work/helix-foundry` and `/home/ubuntu/work/ontology`, exactly. sccache only hits on the same path.
- Outputs, keys and fetched tapes go outside `/home/ubuntu/work/` (use `/home/ubuntu/hc/<flow>/`): the sync below runs `--delete`.
- Copy results back as you go (spot boxes vanish on two minutes' notice). Terminate when done, even on failure, then run the check in section 10.

## 1. Launch

Use the skill's Launch block as is. Tag `Name=eval-<flow>`, keep `$ID` and `$IP`, then
`SSH="ssh -i $HOME/.ssh/helix-perf-benchmark.pem -o StrictHostKeyChecking=accept-new -o IdentitiesOnly=yes -o ServerAliveInterval=30"`.

## 2. Tools the image lacks

The image has Rust (with clippy, rustfmt, sccache), docker, AWS CLI, git, rsync, jq. Foundry needs:

| Tool          | Version | Source of truth                            |
| ------------- | ------- | ------------------------------------------ |
| Go            | 1.26.3  | `backend/go.mod`                           |
| golangci-lint | v1.62.2 | `.github/workflows/backend-check.yml` l.39 |
| Node          | 24      | `.node-version`, `package.json` `engines`  |
| pnpm          | 10.17.0 | `package.json` `packageManager`            |

```bash
$SSH ubuntu@$IP 'set -e; sudo apt-get update -q && sudo DEBIAN_FRONTEND=noninteractive apt-get install -yq python3 zstd
curl -fsSL https://go.dev/dl/go1.26.3.linux-arm64.tar.gz | sudo tar -C /usr/local -xz
echo "export PATH=/usr/local/go/bin:\$HOME/go/bin:\$PATH" >> ~/.profile; . ~/.profile
go install github.com/golangci/golangci-lint/cmd/golangci-lint@v1.62.2
curl -fsSL https://deb.nodesource.com/setup_24.x | sudo -E bash - && sudo apt-get install -yq nodejs
sudo npm install -g pnpm@10.17.0
go version; golangci-lint --version; node -v; pnpm -v'
```

- Run commands under `bash -lc` so `~/.profile` sets `PATH`; on x86 use `linux-amd64`. After a cargo build, `sccache --show-stats` must show zero errors.

## 3. Sync a worktree

```bash
rsync -az --delete --exclude .git --exclude target --exclude node_modules --exclude .next --exclude '.next-*' \
  -e "$SSH" <worktree>/ ubuntu@$IP:/home/ubuntu/work/<helix-foundry|ontology>/
```

- `--delete` wipes box-only files under the target: keep runs in `/home/ubuntu/hc/`. Run `pnpm install --frozen-lockfile` on the box before any pnpm script.
- One worktree per box path: syncing another worktree to it replaces the first's files. Agents sharing a box share one worktree and scope commands (`go test ./evals/...`, `cargo test -p eval <filter>`).

## 4. API keys

Only after the user's yes on the spend (`build.md` Step 3). Never in argv, the repo, a prompt or the server's env.

1. Call `request_secret` with `delivery: "file"`, one key per card. It returns a file path, readable only in its command.
2. Copy and wrap it on the box (OpenAI, for the E3 judge or production verifier: same, `OPENAI_API_KEY`, appended with `>>`):
   ```bash
   scp -i $HOME/.ssh/helix-perf-benchmark.pem -o IdentitiesOnly=yes "<file>" ubuntu@$IP:/home/ubuntu/key.raw
   $SSH ubuntu@$IP 'umask 077; printf "ANTHROPIC_API_KEY=%s\n" "$(cat ~/key.raw)" > ~/bench.env; rm ~/key.raw; grep -c "^ANTHROPIC_API_KEY=." ~/bench.env'
   ```
3. Load it per command: `set -a; . ~/bench.env; set +a; <cmd>`. `bench/ec2/run.sh` sources `~/bench.env` itself (l.29); `bench/ec2/run-ask.sh` reads `~/ask.env` (l.16; copy it). `foundry-evals` reads `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` from its env only (`backend/cmd/foundry-evals/main.go`); `--replay --tape FILE` needs none.
4. Never `ps aux` or `pgrep -af` where a `docker run -e KEY=...` runs. When done: `rm -f ~/bench.env ~/ask.env`, then terminate.

## 5. Containers

| For                                                                                            | Container                                                                                                                                         | Command (verified in)                                              |
| ---------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------ |
| Helix for engine evals (`agent-eval ask --helix-url`, `suite --store helix`, extraction bench) | `ghcr.io/helixdb/helixdb:a29a8d4`, host 6969 → 8080                                                                                               | `bench/ec2/run.sh` l.34, l.57-59                                   |
| Postgres for cryptic arm `readable-pg`                                                         | `pg-cryptic`, `postgres:16`, host 55445                                                                                                           | `bench/cryptic/run.sh` l.39, l.50 (the script starts it)           |
| Postgres fixtures (`agent-eval generate` defaults to `--tables postgres`)                      | any Postgres, `seed.sql` loaded, `EVAL_PG_URL` set                                                                                                | `agent-eval.rs` l.130-133, `crates/eval/src/fixture.rs` l.25       |
| Foundry store tests only (not the Go evals)                                                    | `backend/compose.test.yaml` (MySQL, Vitess, Postgres, SQL Server, Oracle, ClickHouse, MongoDB; arm64 images for SQL Server and Oracle unverified) | `docker compose -f compose.test.yaml up -d --wait` from `backend/` |

Helix, as `run.sh` starts it:

```bash
docker run -d --name helix -p 6969:8080 -e HELIX_HTTP_ADDR=0.0.0.0:8080 -e HELIX_GRPC_ADDR=127.0.0.1:8081 \
  -e DB_PATH=db/ -e HELIX_DATA_DIR=/data -v /home/ubuntu/hc/helix:/data ghcr.io/helixdb/helixdb:a29a8d4
```

- Fresh data dir per dataset, `sudo chown 65532:65532` first (run.sh l.55). Drafting fixtures without Postgres: `agent-eval generate ... --tables csv`.
- Unverified: that `a29a8d4` has an arm64 manifest. Check `docker manifest inspect ghcr.io/helixdb/helixdb:a29a8d4 | jq '.manifests[].platform'`; if not, use x86 (section 9).

## 6. Tapes and results in S3

The template role reads and writes only the sccache bucket. E3 and bench tapes are in `s3://extraction-bench-20261015-d054c9/...`, us-west-1 (`crates/eval/tapes/e3.pin.json`). Two ways:

- **Copy from the laptop (default).** On the laptop: `python3 -I bench/e3_tapes.py fetch [--tapes DIR]` in the engine worktree. It checks every sha256 against the pin and unpacks into the gitignored `crates/eval/tapes/<name>/`, which the sync then carries. Push back after a record the same way: rsync to the laptop, then `bench/e3_tapes.py pin s3://… --region us-west-1 --tapes DIR` there.
- **Task role (when the box must read or write S3 itself).** Per the skill's "Extra AWS access": a role plus instance profile with `helix-dev-box-sccache` and least-privilege access to that bucket's prefix. Launch with `--iam-instance-profile Name=<profile>`. Delete both when done.
- Customer-derived tapes, loads and traces never go to git (`build.md` "What to keep").

## 7. Long runs, in the background

1. **Raise the idle watchdog.** A run waiting on API calls sits under a quarter of a core and powers the box off after 30 min:
   `echo 'IDLE_MINUTES=180' | sudo tee -a /etc/helix-dev-box.conf` (and `MAX_HOURS=` if past 24 h). Say so in the report.
2. **Start detached:**
   ```bash
   $SSH ubuntu@$IP 'mkdir -p ~/hc/<flow>/v<N> && cd ~/work/helix-foundry/backend && set -a && . ~/bench.env && set +a && \
     nohup go run ./cmd/foundry-evals <eval> --out ~/hc/<flow>/v<N> --reps 3 --tape ~/hc/<flow>/tape.jsonl \
     --max-usd <X> --expect-harness <sha> > ~/hc/<flow>/v<N>/run.log 2>&1 < /dev/null &'
   ```
   Engine flows: the `agent-eval` command from `~/work/ontology` (`cargo build --release --bin agent-eval` first).
3. **Watch:** `$SSH ubuntu@$IP 'cat ~/hc/<flow>/v<N>/progress.txt'` (`k/N done … ~Ns left`).
4. **Exit codes** (`foundry-evals`): 0 all scored; 1 some unscored or interrupted (re-run to resume); 2 refused, nothing called (flags, key, `--expect-harness`); 3 stopped at `--max-usd`.
5. **Copy back** often: `rsync -az -e "$SSH" ubuntu@$IP:/home/ubuntu/hc/<flow>/ <worktree>/.claude/hillclimb/<flow>/`. A session-driven loop (`run_in_background: true`) follows `loop.md` "Run on EC2" instead.

## 8. Engine `bench/ec2` scripts

They assume Amazon Linux 2023, user `ec2-user`, NVMe at `/mnt/nvme` (`bench/ec2/setup.sh` l.2, l.40, l.90); the dev box has none of it.

- Don't run `setup.sh`. Build as its l.129 does, in `~/work/ontology`: `cargo build --release --bin extract --bin derive --bin agent-eval`.
- `run.sh` hardcodes `SRC=/mnt/nvme/src`, `OUT`, `DERIVE` (l.37-39), `PY=python3.11` (l.40; Ubuntu 24.04 ships 3.12), `HELIX_DIR` (l.54) and the `extract` path (l.87). Run its steps by hand on EBS paths, or patch a copy outside the repo.
- `run.sh` calls `extract` without its required `--load` (l.87): fix before a paid run (`audit.md`). `run-ask.sh` takes `SRC` and `TARGET` from env (l.20, l.22); `OUT` is hardcoded (l.21).
- Their `aws s3 cp` uploads need the task role (section 6). Seconds here don't compare with the bench's m6id hosts: re-baseline.

## 9. amd64 (Decisions checks)

Decisions recordings are made on arm64 and checked on amd64: Go on arm64 fuses multiply-adds, so `TestMockGolden` and three findings-worker tests differ there (`/Users/xav/GitHub/decisions-worktrees/vr1-runbook.md` l.131-134). Run `go test ./findings/... ./cmd/findings-eval/...` from `backend/` (no `go.work` at the root) on CI or an x86 box. There is no x86 image:

```bash
AMI=$(aws ssm get-parameter --region us-east-2 --name /aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id --query Parameter.Value --output text)
ID=$(aws ec2 run-instances --region us-east-2 --image-id "$AMI" --instance-type c7i.2xlarge \
  --instance-market-options MarketType=spot --instance-initiated-shutdown-behavior terminate \
  --security-group-ids sg-0ad4e50f34150af29 --iam-instance-profile Name=helix-dev-box \
  --key-name <the template's key pair> --block-device-mappings 'DeviceName=/dev/sda1,Ebs={VolumeSize=100}' \
  --tag-specifications 'ResourceType=instance,Tags=[{Key=Name,Value=eval-amd64},{Key=helix-dev-box,Value=true}]' \
  --query 'Instances[0].InstanceId' --output text)
```

- Key pair: read it from the template (`aws ec2 describe-launch-template-versions --region us-east-2 --launch-template-name helix-dev-box --versions '$Default'`). `c7i.2xlarge` is a choice, not a requirement: any x86 2xlarge spot type.
- `scp` `~/.claude-5/skills/ec2-dev-box/bake.sh`, run `sudo bash bake.sh`, expect `BAKE_OK` (arch from `uname -m`). Then section 2. The `helix-dev-box=true` tag keeps it in the teardown check.
- Decisions trees are read only: ship a snapshot, `git -C <dir> archive decisions-access | $SSH ubuntu@$IP 'mkdir -p ~/work/helix-foundry && tar -x -C ~/work/helix-foundry'` (this box only).

## 10. Tear down

```bash
aws ec2 terminate-instances --region us-east-2 --instance-ids "$ID"
aws ec2 describe-instances --region us-east-2 \
  --filters Name=tag:helix-dev-box,Values=true Name=instance-state-name,Values=pending,running,stopping,stopped \
  --query 'Reservations[].Instances[].[InstanceId,InstanceType,LaunchTime,Tags[?Key==`Name`]|[0].Value]' --output text
```

Nothing of yours may be listed. Delete any task role, instance profile, volume or bucket you made, local key files and exports; close any `pscale` tunnel.
