package main

import (
	"context"
	"encoding/json"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

// judgeModel rates a finding useful when its words say "overdue", and stops a call whose cap a thinking model would
// use up before it calls the tool.
type judgeModel struct{}

func (judgeModel) Stream(_ context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	if r.MaxOutput < 1000 {
		return func(yield func(llm.Chunk, error) bool) {
			_ = yield(llm.Usage{In: 100, Out: int64(r.MaxOutput)}, nil) && yield(llm.Stop{Reason: llm.StopMaxTokens}, nil)
		}
	}
	useful := strings.Contains(r.Messages[0].Content[0].(llm.Text).Text, "overdue")
	return func(yield func(llm.Chunk, error) bool) {
		input, _ := json.Marshal(map[string]bool{"useful": useful})
		_ = yield(llm.ToolUse{ID: "t", Name: judgeTool, Input: input}, nil) && yield(llm.Usage{In: 100, Out: 5}, nil) && yield(llm.Stop{Reason: llm.StopToolUse}, nil)
	}
}

func TestPrecisionJudgesTheTopFiveAndWaitsForLabels(t *testing.T) {
	dir := t.TempDir()
	found := filepath.Join(dir, "f.json")
	doc, _ := json.Marshal(map[string]any{"verified": []string{"412 invoices are overdue", "a count", "overdue again", "plain", "plain two", "overdue but sixth"}})
	if err := os.WriteFile(found, doc, 0o644); err != nil {
		t.Fatal(err)
	}
	p := paths{root: dir}
	b := llm.Binding{Model: judgeModel{}}
	rows, err := precisionRows(context.Background(), p, found, b, "scripted")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Status != score.Pass || !strings.Contains(rows[0].Measured, "2/5 useful") {
		t.Fatalf("%+v", rows)
	}
	if rows[1].Status != score.Pending || !strings.Contains(rows[1].Measured, "needs hand labels: 0 of 50") {
		t.Fatalf("no labels is pending: %+v", rows[1])
	}

	// fifty labels, the judge agreeing on all but those it can't tell
	var labels Labels
	for i := range 50 {
		text := map[bool]string{true: "overdue invoices", false: "a plain count"}[i%2 == 0]
		labels.Labels = append(labels.Labels, struct {
			Text   string `json:"text"`
			Useful bool   `json:"useful"`
			Source string `json:"source,omitempty"`
		}{text, i%2 == 0 || i == 1, ""})
	}
	raw, _ := json.Marshal(labels)
	if err := os.MkdirAll(filepath.Dir(p.labels()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.labels(), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err = precisionRows(context.Background(), p, "", b, "scripted")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Status != score.Pending || rows[1].Status != score.Pass || !strings.Contains(rows[1].Measured, "49/50") {
		t.Fatalf("%+v", rows)
	}
	if !strings.Contains(rows[1].Gate, "the hand labels") {
		t.Fatalf("a person's labels are hand labels: %q", rows[1].Gate)
	}

	// labels a second model rated are not called hand labels
	labels.Rater = "second AI model"
	raw, _ = json.Marshal(labels)
	if err := os.WriteFile(p.labels(), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err = precisionRows(context.Background(), p, "", b, "scripted")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rows[1].Gate, "the second AI model labels") || strings.Contains(rows[1].Gate, "hand") {
		t.Fatalf("%q", rows[1].Gate)
	}
}
