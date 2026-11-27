package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

// recordCommand assembles the recordings of a stack run's dump into backend/findings/testdata/<fixture>, or with
// check compares them with what is there. It returns the process exit code.
func recordCommand(p paths, dump string, check bool) int {
	if dump == "" {
		fmt.Fprintln(os.Stderr, "record needs --dump <directory>")
		return 64
	}
	idx, err := score.LoadIndex(dump)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	recs, err := score.Assemble(dump, idx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	changed, err := score.Write(filepath.Join(p.testdata, idx.Fixture), recs, check)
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
