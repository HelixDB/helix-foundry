package main

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
)

func TestPlainReadAndAnswer(t *testing.T) {
	read := json.RawMessage(`{"query":{"start":{"ids":null,"text":null,"type":"Invoice","where":[{"op":">=","prop":"due_on","value":"2026-09-27"},{"op":"not_null","prop":"paid_on","value":null}]},` +
		`"steps":[{"to":"Subscription","dir":"out","via":"invoice_for","where":[]}],"return":{"aggregate":{"at":0,"fns":["count","avg"],"prop":"amount_usd","limit":10,"group_by":{"at":1,"prop":"plan"}}},` +
		`"filters":[{"at":0,"violates":"invoice_for.required"}]}}`)
	want := "every Invoice where due_on >= 2026-09-27 and paid_on is set, then the Subscription linked out through invoice_for, keeping those that break the rule invoice_for.required; take the count, avg of amount_usd for each plan"
	if got := plainRead(read); got != want {
		t.Fatalf("read:\n%s\nwant:\n%s", got, want)
	}
	if got := plainRead(json.RawMessage(`{"other":1}`)); got != `{"other":1}` {
		t.Fatalf("a read of another shape is shown as it is: %s", got)
	}
	for answer, want := range map[string]string{
		`{"result":{"kind":"count","count":412}}`: "412",
		`{"result":{"kind":"group_count","groups":[{"count":2,"value":"2023-04"},{"count":1,"value":"2022-03"}]}}`:                                                                        "2 groups: 2023-04=2 2022-03=1",
		`{"result":{"kind":"fold","total":{"values":9,"results":{"avg":2.5,"count":9}},"groups":[{"key":{"id":"sACC-1","type":"Account"},"values":4,"results":{"avg":null,"count":4}}]}}`: "over 9 values: avg 2.5, count 9\n  sACC-1 (4 values): avg none, count 4",
		`{"result":{"kind":"rows","rows":[{"cells":["2026-06-01"]}],"total":120}}`:                                                                                                        "[2026-06-01]",
	} {
		if got := plainAnswer(json.RawMessage(answer)); got != want {
			t.Fatalf("answer %s:\n%q\nwant\n%q", answer, got, want)
		}
	}
}

// The worklist of the committed recordings holds findings no label holds, each once, with its proof, and fills the labels to 50.
func TestWorklistOfTheRecordings(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	recs, err := score.LoadDir(filepath.Join(root, "findings", "testdata", "acme"))
	if err != nil || recs["anchor"].Name == "" {
		t.Skip("no Acme recordings")
	}
	vc, err := score.LoadDir(filepath.Join(root, "findings", "testdata", "vc"))
	if err != nil || len(vc) == 0 {
		t.Skip("no VC recordings")
	}
	labelled := map[string]bool{"sSUB-2003 holds 38% of amount_usd on Invoice.": true}
	items, err := worklist(recs, vc, labelled, 44)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 44 {
		t.Fatalf("%d findings, want 44", len(items))
	}
	seen := map[string]bool{}
	for i, it := range items {
		if it.ID != i+1 || it.Claim == "" || it.Proof == "" || seen[it.Claim] || labelled[it.Claim] {
			t.Fatalf("item %d: %+v", i, it)
		}
		seen[it.Claim] = true
	}
	dir := t.TempDir()
	if err := writeWorklist(dir, items, 6); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "labels-worklist.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil || len(rows) != 45 || strings.Join(rows[0], ",") != strings.Join(worklistColumns, ",") {
		t.Fatalf("csv: %v, %d rows, header %v", err, len(rows), rows[0])
	}
	page, _ := os.ReadFile(filepath.Join(dir, "labels-worklist.html"))
	if strings.Contains(string(page), "{{") || !strings.Contains(string(page), "44 findings here; 6 more are labelled already, which makes 50") {
		t.Fatalf("page placeholders: %.300s", page)
	}
}

func TestApplyLabelsTakesYesAndNoAndKeepsWhatIsThere(t *testing.T) {
	root := t.TempDir()
	p := newPaths(root)
	if err := os.MkdirAll(filepath.Dir(p.labels()), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := `{"labels":[{"text":"kept","useful":true,"source":"plant P1"}],"to_label":["now labelled","still open"]}`
	if err := os.WriteFile(p.labels(), []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	filled := "id,family,claim,proof,useful,note\n1,a,now labelled,\"p\nq\",Yes,\n2,a,said no,p,no,\n3,a,left blank,p,,\n4,a,skipped,p,skip,\n5,a,kept,p,no,\n"
	added, skipped, err := applyLabels(p, strings.NewReader(filled), "second AI model")
	if err != nil || added != 2 || skipped != 2 {
		t.Fatalf("added %d skipped %d: %v", added, skipped, err)
	}
	var got Labels
	raw, _ := os.ReadFile(p.labels())
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Labels) != 3 || got.Labels[0].Text != "kept" || !got.Labels[0].Useful || got.Labels[1].Text != "now labelled" || !got.Labels[1].Useful ||
		got.Labels[2].Text != "said no" || got.Labels[2].Useful || got.Labels[2].Source != "" {
		t.Fatalf("labels %+v", got.Labels)
	}
	if len(got.ToLabel) != 1 || got.ToLabel[0] != "still open" {
		t.Fatalf("to_label %v", got.ToLabel)
	}
	if got.Rater != "second AI model" || got.words() != "second AI model" {
		t.Fatalf("the file says who rated: %q", got.Rater)
	}
	if _, _, err := applyLabels(p, strings.NewReader("id,claim,useful\n1,more,yes\n"), ""); err == nil || !strings.Contains(err.Error(), "second AI model") {
		t.Fatalf("a person's labels are not put among a model's: %v", err)
	}
	for _, bad := range []string{"id,claim\n1,x\n", "id,claim,useful\n1,x,maybe\n", ""} {
		if _, _, err := applyLabels(p, strings.NewReader(bad), "second AI model"); err == nil {
			t.Fatalf("%q is refused", bad)
		}
	}
}
