# Test box slots and the final run

Parallel stack slots on the test box: `dd-slot-<b|c|d|e|f>`, each a privileged docker:dind with its own dockerd and network
namespace (the stack's fixed ports never clash between slots), no pids/nproc limit, `/var/lib/docker` in `~/slots/<slot>/docker`
(loaded images survive a removed container), `/work` = `~/slots/<slot>/src`, `/jobs`, `/logs`, host go 1.26.3 on PATH. These
files are installed in the box's `~/slots` (`scp tests/stack/slots/* ddbox:slots/`); the sandbox-side driver is `final`.

| file                                                                                               | where   | what                                                                                                                                                                                                                                           |
| -------------------------------------------------------------------------------------------------- | ------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `create <slot>...`                                                                                 | box     | (re)creates slots; images already in `~/slots/<slot>/docker` are kept                                                                                                                                                                          |
| `job <slot> <job> "<cmd>"`, `log <slot> <job> [n]`, `run <slot> "<cmd>"`, `load <slot> <image>...` | box     | detached job (command stored as `/jobs/<job>.cmd`), its log with `RC=`, blocking command, image copy from the host                                                                                                                             |
| `images <srcdir> <tag> <slot>...`                                                                  | box     | builds `helix-foundry/{foundry,site}:<tag>` on the host from a clean copy of `srcdir`, loads them into the slots and retags `:stack`/`:local` inside them (refuses a slot with containers running; never touches the host's `:stack`/`:local`) |
| `prep <slot>...`                                                                                   | box     | `go mod vendor` into the slot's copy (a sync deletes it)                                                                                                                                                                                       |
| `assemble <slot> <keep>`                                                                           | box     | finishes a recording the script's own `findings-eval record` failed on (see below)                                                                                                                                                             |
| `env.sh`, `flows.sh`, `record.sh`, `score.sh`, `proofwatch.sh`, `splice.py`                        | slot    | what the jobs run                                                                                                                                                                                                                              |
| `final`                                                                                            | sandbox | one command per task                                                                                                                                                                                                                           |

## Final run, after integration (head in worktree `<wt>`, e.g. `foundry-stack` reset to the integrated head)

```
tests/stack/slots/final images - <wt> <tag> b c d e f          # one build, loaded everywhere (about 1 min + ~1 min per slot)
tests/stack/slots/final acme-noai   <slot> <wt>                 # Acme no-AI recording
tests/stack/slots/final acme-model  <slot> <wt>                 # Acme model recording (bills about $0.4)
tests/stack/slots/final vc-noai-base|7d|14d  <slot> <wt>        # VC no-AI recording of one snapshot, in a stack of its own
tests/stack/slots/final vc-model-base|7d|14d <slot> <wt>        # VC model recording of one snapshot (bills about $0.4-0.8 the base one)
tests/stack/slots/final vc-5k       <slot> <wt>                 # the 5k fund: generates it, records the passes the plan's row counts
tests/stack/slots/final score       <slot> <wt>                 # gates, recorded detectors, replay, swarm, precision on the tree's recordings
tests/stack/slots/final flows       <slot> <wt> [full press excluded dbdown upgrade models]
```

The plan's bound of 16 queries a criteria holds the planted synonym (V7: 14 queries) or the planted path (V6: 16), not both beside the base 13 (17), while the hunter row wants each proposed, confirmed by the harness and found. So the model recordings of the fund's snapshots do not all confirm in the order the hunter proposed: `FINDINGS_RECORD_CONFIRM_FIRST=V6|V7` (default unset: that order) names the planted variant the harness confirms first, the other is then tried and, when the criteria have no room, refused and recorded in the index as unconfirmed with a closed reason (`not_proposed`, `refused_for_room`, `refused`, `pending`), which the report's hunter row prints. `final vc-model-base` confirms V7 first, `final vc-model-7d` V6 first and `final vc-model-14d` the hunter's order, so the three recordings together show each variant confirmed and found under the unchanged bound.

A workspace's background Helix requests are bounded at 20,000 a UTC day (plan §12) and a recording is bound by it, never past it: the fund's three snapshots together need about 27,000 (two runs on each load, 2,200-2,300 requests a load at the 400 fund), so each snapshot is a recording of its own in its own slot (about 9,500 requests, 2.7 h), and the recorder itself waits for the UTC day to change (`day-room` lines in the job log) before a load that would not fit. The 5k fund has 166 leads, 6 of them seeded as dismissed, so 160 hits at 20 a run: ⌈160/20⌉ = 8 phases (two on the first load, then one after each of 6 further loads), 7 loads in all, about 26,000-34,000 background requests (a first load of about 2,050, each later one 4,000-5,300, dearer as the open leads it re-checks grow), so 2 UTC days at the least and in practice 3. `--runs` at 5k replaces the 6 loops the hits give and is for a short try, not a recording.

Each syncs `<wt>` into the slot, vendors, and starts a detached job (`rec-<task>`, `score`, `flows`); read it with
`ssh ddbox '~/slots/log <slot> <job> 30'` (steps: `grep -a "=== " ~/slots/<slot>/logs/<job>.log`). A recording keeps its dump,
testdata and foundry log in `~/slots/<slot>/logs/keep-<task>`. Acme is recorded on two paths whose recordings carry the same file names, so each has a directory of its own and `pull` puts them there: `acme-noai` into `backend/findings/testdata/acme/` (no AI: it holds no decision and no agent finding), `acme-model` into `backend/findings/testdata/acme-model/`; the VC recordings differ by name (`vc.noai`, `vc.model`) and share `vc/`. `findings-eval gates` and `TestDetectRecordedAcme` read both directories; a missing `acme-model/` is a pending gate row and a failing test. Then:

```
tests/stack/slots/final pull <slot> <task> <wt>          # keep-<task>/testdata[-assembled]/<acme|vc> into <wt>'s backend/findings/testdata (acme-model into acme-model/)
```

The images in use (a8342283d935 foundry, d28a2fd1de3b site) are tagged `:stack` and `:local` in every slot; `FINAL_TAG=<tag>` in
a job's environment runs `<tag>` instead. `FOUNDRY_AGENT_IMAGE=<image>` does the same for the ontology agent, which `assemble` also uses (default `dd/ontology-agent:findings-reads`). A tag is letters, digits, `_`, `.` and `-`, a letter or digit first. A recording, flow or score job needs its slot idle (one stack at a time per slot).

If the recorder's own assembling fails (`record.sh` still keeps the dump and exits with its status): run
`final assemble <slot> <task>`, which splices the verbatim stored proofs (`proofwatch.sh`) into the dump (MySQL's JSON type
rewrites a double's digits, so a dumped proof no longer matches its answers) and runs `findings-eval record` on the box; then
`pull` takes `testdata-assembled`. A recorder that does this itself makes the step unnecessary.

## Measured durations (slot b unless noted; the same on any slot)

| task                                                                      | time                                                                                            | source                        |
| ------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------- | ----------------------------- |
| image build (foundry 20 s cold, site 39 s)                                | 1 min                                                                                           | `images`, 16:35Z 11-29        |
| image load into a slot                                                    | ~1 min per slot (two images, 0.7 GB)                                                            |                               |
| flows full no-AI (32 specs, 12 run)                                       | 1 h 20                                                                                          | 4,789 s on slot D, 11-29      |
| flows excluded / dbdown / upgrade from v0.0.18                            | 11 / 26 / 12 min                                                                                | 682 / 1,548 / 734 s           |
| flows models spec (Acme swarm, VC hunter)                                 | 44 min                                                                                          | 2,620 s                       |
| Acme no-AI recording                                                      | 2.5 h                                                                                           | 21:44-00:12Z and 06:34-09:02Z |
| Acme model recording                                                      | 2.6-3.3 h                                                                                       | 00:24-03:00Z, 07:33-10:54Z    |
| VC no-AI recording (3 snapshots x 3 runs)                                 | 5.7 h                                                                                           | 04:01-09:46Z                  |
| VC model recording                                                        | not finished: the hunt's pass outlasted the 30 min wait twice (run 4 at +1.5 h, 5.6 h in try 2) |                               |
| gate scoring (`score`: build, detectors, replay, gates, swarm, precision) | 2.5 min warm (3 min cold)                                                                       | 16:41-16:43Z                  |
