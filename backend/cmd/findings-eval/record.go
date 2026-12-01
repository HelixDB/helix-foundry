package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

// recordCommand assembles the recordings of a stack run's dump into backend/findings/testdata/<fixture> (acme-model for the model path's Acme), or with
// check compares them with what is there. It returns the process exit code.
func recordCommand(p paths, dump string, check bool, prefix, ai, engine string) int {
	if dump == "" {
		fmt.Fprintln(os.Stderr, "record needs --dump <directory>")
		return 64
	}
	idx, err := score.LoadIndex(dump)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	plan, stop := enginePlans(engine)
	defer stop()
	recs, err := score.Assemble(dump, idx, plan)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if prefix != "" {
		renamed := map[string]score.Recording{}
		for name, r := range recs {
			if rest, ok := strings.CutPrefix(name, "vc"); ok && !strings.HasPrefix(rest, "+") {
				name = prefix + rest
				r.Name = name
			}
			renamed[name] = r
		}
		recs = renamed
	}
	dir := idx.Fixture
	if dir == "acme" && ai == "model" {
		dir = "acme-model"
	}
	changed, err := score.Write(filepath.Join(p.testdata, dir), recs, check)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	verb := "wrote"
	if check {
		verb = "stale:"
	}
	fmt.Printf("%d recordings of %s from %s; %s %v\n", len(recs), idx.Fixture, dump, verb, changed)
	if check && len(changed) > 0 {
		return 1
	}
	return 0
}
