// Command findings-eval is the evaluation harness of decision discovery (plan §14): it scores recorded runs against the
// generators' ground truth, runs the gate-mutation sweep and the leak matrix, and runs the model half (the swarm and
// the hunters) against recorded reads, with a real provider or a scripted model.
//
//	go run ./backend/cmd/findings-eval gates            every deterministic gate, one table
//	go run ./backend/cmd/findings-eval swarm            the swarm on the Acme recording, a real provider (key in the env)
//	go run ./backend/cmd/findings-eval swarm --scripted the same harness with a scripted model: no key
//	go run ./backend/cmd/findings-eval swarm --validate [--engine bin] [--trace f]   the model's reads held to the engine's parser; every model call written to f
//	go run ./backend/cmd/findings-eval hunter --fixture vc [--scripted] [--runs 3]
//	go run ./backend/cmd/findings-eval drafts [--scripted|--live]   score the hunt drafts (replay of the recording by default)
//	go run ./backend/cmd/findings-eval precision [--findings f.json]   the swarm's precision@5 by an LLM judge, checked against labels a person or a second model rated
//	go run ./backend/cmd/findings-eval record --dump <dir> [--check]   assemble the recordings of a stack run (scripts/findings-record.sh)
//	go run ./backend/cmd/findings-eval labels   seed tests/findings/acme/labels.json from the plants; list the rest for a person
//	go run ./backend/cmd/findings-eval labels --worklist <dir> [--also dirs]   the page and CSV a person labels findings in
//	go run ./backend/cmd/findings-eval labels --apply <filled.csv>   put a filled worklist's yes and no into labels.json
//	go run ./backend/cmd/findings-eval replay --recording <file> [--only text]   every signal a recording makes, with its verdict
//
// It exits 1 when a gate fails and 2 when one is still pending (its recording does not exist yet).
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: findings-eval gates|swarm|hunter|drafts|precision|record|replay|labels [flags]")
		return 64
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	root := fs.String("root", "", "the repository root (default: found from the working directory)")
	noGo := fs.Bool("no-go", false, "gates: skip the Go tests that are gates (the mutation sweep, the leak matrix, the goldens)")
	scripted := fs.Bool("scripted", false, "swarm, hunter, drafts: a scripted model instead of the provider in the environment")
	findingsFile := fs.String("findings", "", "precision: the file `swarm --out` wrote, whose first five verified findings are judged")
	live := fs.Bool("live", false, "drafts: draft with the provider in the environment and record it, instead of replaying the recording")
	fixture := fs.String("fixture", "", "swarm, hunter: acme (default for swarm) or vc (default for hunter)")
	rec := fs.String("recording", "", "swarm, replay: the recording to run on (default testdata/acme/anchor.json, or testdata/vc/vc.noai.json for vc)")
	runs := fs.Int("runs", 3, "hunter: runs allowed to propose the planted variants")
	dump := fs.String("dump", "", "record: the directory the stack run dumped its phases to (index.json and <phase>.*.jsonl)")
	check := fs.Bool("check", false, "record: compare with the recordings in testdata and write nothing; exit 1 when they differ")
	ai := fs.String("ai", "none", "record: none or model, the path the dump was recorded on: the model path's Acme recording goes to testdata/acme-model, never over the no-AI one")
	prefix := fs.String("prefix", "", "record: name the vc recordings from this prefix (5k for the 5k fixture) instead of vc")
	only := fs.String("only", "", "replay: print only the signals whose family, key or words hold this text")
	engine := fs.String("engine", cmp.Or(os.Getenv("FINDINGS_RECORD_ENGINE"), "ontology-agent"), "record: the ontology agent that plans each recording's catalogue (the build the stack ran): a binary, or docker:<image> to run that image's agent in a container")
	worklistDir := fs.String("worklist", "", "labels: write the page and CSV a person labels findings in to this directory")
	also := fs.String("also", "", "labels --worklist: more recording directories (comma-separated) to take findings from: the model path's Acme and the fund's")
	apply := fs.String("apply", "", "labels: put the yes and no of this filled worklist CSV into tests/findings/acme/labels.json")
	rater := fs.String("rater", "", "labels --apply: who rated the CSV, written into labels.json (for example \"second AI model\"); empty is a person, by hand")
	out := fs.String("out", "", "swarm: write the verified findings' words here, for hand labelling")
	validate := fs.Bool("validate", false, "swarm: hold each read a model writes to the ontology agent named by --engine, and refuse what it refuses")
	trace := fs.String("trace", "", "swarm: write every model call (what it was shown, what it wrote, why it stopped) to this file, one JSON line each")
	if err := fs.Parse(args[1:]); err != nil {
		return 64
	}
	r, err := repoRoot(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var rows []score.Row
	switch args[0] {
	case "gates":
		rows = Gates(ctx, newPaths(r), *noGo)
	case "swarm":
		rows, err = swarmCommand(ctx, newPaths(r), *fixture, *rec, *scripted, *out, *trace, engineOf(*validate, *engine))
	case "record":
		return recordCommand(newPaths(r), *dump, *check, *prefix, *ai, *engine)
	case "labels":
		switch {
		case *worklistDir != "":
			return worklistCommand(newPaths(r), *worklistDir, *also)
		case *apply != "":
			return applyCommand(newPaths(r), *apply, *rater)
		}
		return labelsCommand(newPaths(r))
	case "replay":
		return replayCommand(*rec, *only)
	case "precision":
		rows, err = precisionCommand(ctx, newPaths(r), *findingsFile)
	case "drafts":
		mode := "replay"
		switch {
		case *scripted:
			mode = "scripted"
		case *live:
			mode = "live"
		}
		rows = draftRows(ctx, newPaths(r), mode)
	case "hunter":
		rows, err = hunterCommand(ctx, r, *fixture, *scripted, *runs)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		return 64
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if score.Print(os.Stdout, rows) {
		return 0
	}
	for _, row := range rows {
		if row.Status == score.Fail {
			return 1
		}
	}
	return 2
}

// engineOf is the engine swarm holds a model's reads to: the one named, when it is asked to.
func engineOf(validate bool, engine string) string {
	if validate {
		return engine
	}
	return ""
}

// repoRoot is the directory with backend/go.mod, from root or the working directory up.
func repoRoot(root string) (string, error) {
	if root != "" {
		return filepath.Abs(root)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "backend", "go.mod")); err == nil {
			return dir, nil
		}
		if up := filepath.Dir(dir); up != dir {
			dir = up
			continue
		}
		return "", fmt.Errorf("no backend/go.mod above the working directory: pass --root")
	}
}
