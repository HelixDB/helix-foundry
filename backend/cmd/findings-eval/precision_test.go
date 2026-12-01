package main

import (
	"context"
	"encoding/json"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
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
	if len(rows) != 3 || rows[0].Status != score.Pass || !strings.Contains(rows[0].Measured, "2/5 useful") {
		t.Fatalf("%+v", rows)
	}
	if rows[1].Status != score.Pending || !strings.Contains(rows[1].Measured, "holds no cards") {
		t.Fatalf("a file with no cards leaves the card row pending: %+v", rows[1])
	}
	if rows[2].Status != score.Pending || !strings.Contains(rows[2].Measured, "needs hand labels: 0 of 50") {
		t.Fatalf("no labels is pending: %+v", rows[2])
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
	if len(rows) != 5 || rows[0].Status != score.Pending || rows[1].Status != score.Pending || rows[2].Status != score.Pass || !strings.Contains(rows[2].Measured, "49/50") {
		t.Fatalf("%+v", rows)
	}
	if !strings.Contains(rows[2].Gate, "the hand labels") {
		t.Fatalf("a person's labels are hand labels: %q", rows[2].Gate)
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
	if !strings.Contains(rows[2].Gate, "the second AI model labels") || strings.Contains(rows[2].Gate, "hand") {
		t.Fatalf("%q", rows[2].Gate)
	}
}

// capturing is a judge that rates a finding useful when what it is shown says "overdue" and keeps every request.
type capturing struct {
	mu   *sync.Mutex
	seen *[]llm.Request
}

func (c capturing) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	c.mu.Lock()
	*c.seen = append(*c.seen, r)
	c.mu.Unlock()
	return judgeModel{}.Stream(ctx, r)
}

func shown(r llm.Request) string { return r.Messages[0].Content[0].(llm.Text).Text }

// A decision's card is what its page shows: the sentence with each number's read, the action, the options and tradeoff as the
// model's judgement, and what would flip it.
func TestACardShowsWhatThePageShows(t *testing.T) {
	text := findings.Rendered{Template: "agent.count", Slots: map[string]findings.Slot{
		"n":    {V: findings.Num{D: decimal.NewFromInt(61)}, Unit: findings.UnitCount{Type: "Subscription"}},
		"what": {Unit: findings.UnitName{Kind: findings.NameRule, Name: "renewal_due"}}}}
	body := findings.Decision{Action: findings.Action{Kind: findings.ActionContact, Targets: []findings.EntityRef{{Type: "Subscription", ID: "sSUB-1"}}},
		Options:  []findings.Option{{Label: "Ask owners for a call", Cost: "A few hours"}, {DoNothing: true, Label: findings.DoNothingLabel}},
		Tradeoff: "Time taken from newer work",
		Flips: []findings.Flip{findings.ThresholdFlip{Claim: "c2"},
			findings.RemovalFlip{Change: findings.UnsetProp{Entity: findings.EntityRef{Type: "Subscription", ID: "sSUB-1"}, Prop: "status"}, Impact: "i1", Pred: "derived:renewal_due"}}}
	segs := text.Segments(findings.PlainNames{})
	for i, s := range segs {
		if v, ok := s.(findings.SegmentValue); ok && v.Slot == "n" {
			v.E, v.Pointer = "r18", "/result/count"
			segs[i] = v
		}
	}
	got := cardOf(segs, "decision", "flags", body).Text()
	for _, want := range []string{"Sentence: 61 Subscriptions renewal_due.", "n = 61 Subscriptions (read r18, /result/count)", "Action proposed: contact Subscription:sSUB-1",
		"Options (the model's judgement, not proven):", "- Ask owners for a call (cost: A few hours)", "- Do nothing", "Tradeoff (the model's judgement, not proven): Time taken from newer work",
		"the margin of claim c2 changing sign", "unsetting status of Subscription:sSUB-1 ends derived:renewal_due (the engine confirmed it)"} {
		if !strings.Contains(got, want) {
			t.Errorf("the card lacks %q:\n%s", want, got)
		}
	}
	if plain := cardOf(segs, "insight", "outlier", findings.Insight{}).Text(); strings.Contains(plain, "Options") || strings.Contains(plain, "Action") {
		t.Errorf("an insight has no action:\n%s", plain)
	}
}

// The agent findings of a recorder dump are cards, in the dump's order; a detector's findings are not.
func TestCardsAreReadFromARecorderDump(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.findings.jsonl")
	rows := []string{
		`{"kind":"change","family":"trend","origin":"detector","body_json":{"k":"change","dir":"up","after":"r1","before":"r2","claims":[]},"text_json":[{"text":"a detector's"}]}`,
		`{"kind":"change","family":"segment_trend","origin":"agent","body_json":{"k":"change","dir":"up","after":"r1","before":"r4","claims":["c1"]},"text_json":[{"slot":"what","value":"ended_on"},{"text":": "},{"slot":"before","value":"40 Subscriptions","pointer":"/result/count","evidence":"r4"},{"text":" before."}]}`,
		`{"kind":"decision","family":"flags","origin":"agent","body_json":{"k":"decision","goal":"g","flips":[{"k":"removal","pred":"derived:renewal_due","change":{"k":"unset","prop":"status","entity":{"id":"sSUB-2008","type":"Subscription"}},"impact":"i1"}],"action":{"kind":"contact","targets":[{"id":"sSUB-2008","type":"Subscription"}]},"options":[{"id":"o1","cost":"A few hours","label":"Ask owners to call","serves":null,"do_nothing":false},{"id":"nothing","cost":"","label":"Do nothing","serves":null,"do_nothing":true}],"rests_on":["c1"],"tradeoff":"Time"},"text_json":[{"slot":"n","value":"61 Subscriptions","pointer":"/result/count","evidence":"r18"},{"text":" "},{"slot":"what","value":"renewal_due"},{"text":"."}]}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cards, err := cardsFromDump(path)
	if err != nil || len(cards) != 2 {
		t.Fatalf("%v %+v", err, cards)
	}
	if cards[0].Sentence != "ended_on: 40 Subscriptions before." || cards[1].Sentence != "61 Subscriptions renewal_due." || cards[1].Action != "contact Subscription:sSUB-2008" || len(cards[1].Flips) != 1 || len(cards[1].Options) != 2 {
		t.Fatalf("%+v", cards)
	}
	doc, err := readFindings(path)
	if err != nil || len(doc.Verified) != 2 || doc.Verified[1] != "61 Subscriptions renewal_due." {
		t.Fatalf("%v %+v", err, doc)
	}
}

// The card row is new and the sentence row is what it was: the sentence judge is asked the same system prompt of the same
// sentences, never the card; the card judge sees the card. The labels' agreement is also split into the findings' labels and the
// leads', the card judge's on the labels' sentences alone.
func TestTheCardRowBesideTheSentenceRow(t *testing.T) {
	dir := t.TempDir()
	found := filepath.Join(dir, "f.json")
	doc, _ := json.Marshal(map[string]any{"verified": []string{"overdue invoices", "plain count"},
		"cards": []Card{{Sentence: "overdue invoices", Kind: "decision", Family: "flags", Action: "contact x"}, {Sentence: "plain count", Kind: "insight", Family: "outlier"}}})
	if err := os.WriteFile(found, doc, 0o644); err != nil {
		t.Fatal(err)
	}
	var labels Labels
	for i := range 50 {
		text := map[bool]string{true: "overdue invoices", false: "a plain count"}[i%2 == 0]
		if i >= 40 {
			text = "Acme fits: a thing. Missed: passed on 2023-04-11 (Deal). overdue"
		}
		labels.Labels = append(labels.Labels, struct {
			Text   string `json:"text"`
			Useful bool   `json:"useful"`
			Source string `json:"source,omitempty"`
		}{text, i%2 == 0 || i >= 40, ""})
	}
	p := paths{root: dir}
	raw, _ := json.Marshal(labels)
	if err := os.MkdirAll(filepath.Dir(p.labels()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.labels(), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []llm.Request
	rows, err := precisionRows(context.Background(), p, found, llm.Binding{Model: capturing{&mu, &seen}}, "scripted")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 || !strings.Contains(rows[0].Measured, "1/2 useful") || !strings.Contains(rows[1].Measured, "1/2 useful") {
		t.Fatalf("%+v", rows)
	}
	if !strings.Contains(rows[3].Measured, "40 of the findings' labels: 40/40") || !strings.Contains(rows[3].Measured, "10 lead labels: 10/10") ||
		!strings.Contains(rows[4].Measured, "40 of the findings' labels: 40/40") || !strings.Contains(rows[4].Measured, "10 lead labels: 10/10") {
		t.Fatalf("%q / %q", rows[3].Measured, rows[4].Measured)
	}
	sentence, card := 0, 0
	for _, r := range seen {
		switch r.System {
		case judgeSystem:
			sentence++
			if strings.Contains(shown(r), "Sentence:") || strings.Contains(shown(r), "Action proposed") {
				t.Errorf("the sentence judge was shown a card: %s", shown(r))
			}
		case cardSystem:
			card++
			if !strings.Contains(shown(r), "Sentence:") {
				t.Errorf("the card judge was not shown a card: %s", shown(r))
			}
		default:
			t.Errorf("another prompt: %s", r.System)
		}
	}
	if sentence != 2+50 || card != 2+50 {
		t.Fatalf("%d sentence calls, %d card calls", sentence, card)
	}
	if !isLeadText(labels.Labels[45].Text) || isLeadText("Axiloop fits: a thing.") || isLeadText("400 Invoices of 1,611 Invoices, 24.8%.") {
		t.Fatal("a lead's words are the lead templates'")
	}
}
