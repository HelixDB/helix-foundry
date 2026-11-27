package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

// replayCommand prints what the detectors and the gate make of one recording: every signal with its family, key,
// verdict and words, to see why a plant was or was not found.
func replayCommand(file, only string) int {
	rec, err := score.LoadRecording(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	rep, err := rec.Replay()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, o := range rep.Observed {
		line := fmt.Sprintf("%-9v %-14s %-8s %s\n    %s", o.Verified, o.Signal.Family, o.Signal.Kind, o.Key, o.Text)
		if only == "" || strings.Contains(line, only) {
			fmt.Println(line)
			if !o.Verified {
				fmt.Printf("    rejected: %+v\n", o.Verdict)
			}
		}
	}
	fmt.Printf("%d signals, %d verified, %d notes\n", len(rep.Observed), len(rep.Fingerprints), len(rep.Out.Notes))
	return 0
}
