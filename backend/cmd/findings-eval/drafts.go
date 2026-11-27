package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

// draftRecord is where a live run of the drafts is kept for replay: backend/findings/testdata/vc/drafts.record.json.
func (p paths) draftRecord() string { return filepath.Join(p.testdata, "vc", "drafts.record.json") }

var (
	draftScoreLine   = regexp.MustCompile(`DRAFT-SCORE (\S+) recall=([\d.]+) precision=([\d.]+) found=(\d+) meant=(\d+) cost=(\d+) status=(".*")`)
	draftAverageLine = regexp.MustCompile(`DRAFT-AVERAGE recall=([\d.]+) precision=([\d.]+) cost=(\d+) drafts=(\d+)`)
	draftModelLine   = regexp.MustCompile(`DRAFT-MODEL (.*)`)
)

// draftRows scores the drafting path of DraftFoundryHunt (the api package's TestDraftScoring, which holds its prompt,
// tool and parse) on tests/findings/vc/drafts.json, with the scripted drafter (the scorer's own check), a recording of
// a real model's drafts (replay), or the provider in the environment (live, which writes the recording).
func draftRows(ctx context.Context, p paths, mode string) []score.Row {
	label := map[string]string{"scripted": "Drafts, scripted drafter", "replay": "Drafts, recorded model", "live": "Drafts, live model"}[mode]
	const recall, precision = "recall (average) ≥ 0.8", "precision (average) ≥ 0.9"
	if mode == "replay" {
		if _, err := os.Stat(p.draftRecord()); err != nil {
			return []score.Row{score.Waiting(label, recall+"; "+precision, "no recording: run `findings-eval drafts --live` with a provider in the environment")}
		}
	}
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "-run", "TestDraftScoring", "./api")
	cmd.Dir = filepath.Join(p.root, "backend")
	cmd.Env = append(os.Environ(), "FINDINGS_EVAL_DRAFTS="+mode)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	runErr := cmd.Run()
	text := out.String()
	avg := draftAverageLine.FindStringSubmatch(text)
	if avg == nil {
		return []score.Row{score.Verdict(label, recall+"; "+precision, "did not run", false, tail(text, 15)...)}
	}
	if m := draftModelLine.FindStringSubmatch(text); m != nil && mode != "scripted" {
		label = "Drafts, " + m[1]
	}
	var detail []string
	for _, m := range draftScoreLine.FindAllStringSubmatch(text, -1) {
		detail = append(detail, fmt.Sprintf("%s: recall %s, precision %s (found %s, meant %s, $%.4f) %s", m[1], m[2], m[3], m[4], m[5], micros(m[6]), m[7]))
	}
	r, _ := strconv.ParseFloat(avg[1], 64)
	pr, _ := strconv.ParseFloat(avg[2], 64)
	cost := micros(avg[3])
	measured := fmt.Sprintf("recall %.2f, precision %.2f, $%.4f over %s drafts", r, pr, cost, avg[4])
	if mode == "scripted" {
		// The confirmed hunt drafted for every text: the thresholds must tell it from a good draft.
		return []score.Row{score.Verdict(label+": the scorer tells a bad draft", "scripted baseline fails the thresholds", measured, runErr == nil && (r < 0.8 || pr < 0.9), detail...)}
	}
	return []score.Row{score.Verdict(label, recall+"; "+precision, measured, runErr == nil && r >= 0.8 && pr >= 0.9, detail...)}
}

func micros(s string) float64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return float64(n) / 1e6
}
