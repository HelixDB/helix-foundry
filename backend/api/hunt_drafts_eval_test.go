package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/provider"
	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
)

// The draft scoring of plan §14, which `go run ./backend/cmd/findings-eval drafts` runs: the goal texts of
// tests/findings/vc/drafts.json go through the drafting path of DraftFoundryHunt (its prompt, its one tool, its parse
// and check, its retry) on a model, and each drafted hunt's answer over the fund's tables, by the reference engine
// (score.VCEngine), is scored against the set the person means. FINDINGS_EVAL_DRAFTS names the model:
//
//	scripted  a model that drafts the confirmed hunt for every text (the harness's own check)
//	replay    the recording of a real model's drafts (testdata/drafts/vc.json)
//	live      the provider in the environment, written to that recording
//
// Without it the test is skipped. It prints one DRAFT-SCORE line a text, a DRAFT-AVERAGE line, which the command turns
// into rows, and a DRAFT-AVERAGE-MEANT line: the same mean over the texts whose meant set is not empty, and how many
// are vacuous. Only the scripted model's numbers are asserted here.

const draftRecordPath = "../findings/testdata/drafts/vc.json"

type recordedReply struct {
	Tool                           string          `json:"tool,omitempty"`
	Input                          json.RawMessage `json:"input,omitempty"`
	In, Out, CacheRead, CacheWrite int64
	Refused                        string `json:"refused,omitempty"`
}

func (r recordedReply) usage() llm.Usage {
	return llm.Usage{In: r.In, Out: r.Out, CacheRead: r.CacheRead, CacheWrite: r.CacheWrite}
}

type draftRecord struct {
	Model   string                     `json:"model"`
	Pricer  llm.Pricer                 `json:"pricer"`
	Replies map[string][]recordedReply `json:"replies"`
}

// recorder is a model that records what it answers (live), or answers from a recording (replay).
type recorder struct {
	mu    sync.Mutex
	inner llm.Model
	rec   *draftRecord
	used  map[string]int
	// unanswered counts the requests a replay was asked that the recording holds no answer to
	unanswered int
	// last is the tool input of the latest live answer, printed with a draft that failed
	last json.RawMessage
}

func requestKey(r llm.Request) string {
	raw, _ := json.Marshal(r)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (m *recorder) Stream(ctx context.Context, r llm.Request) iter.Seq2[llm.Chunk, error] {
	key := requestKey(r)
	if m.inner == nil {
		m.mu.Lock()
		n := m.used[key]
		m.used[key]++
		replies := m.rec.Replies[key]
		if n >= len(replies) {
			m.unanswered++
		}
		m.mu.Unlock()
		return func(yield func(llm.Chunk, error) bool) {
			if n >= len(replies) {
				yield(nil, errors.New("the recording has no answer to this request: the prompt changed, record again with --live"))
				return
			}
			rep := replies[n]
			if rep.Refused != "" {
				_ = yield(rep.usage(), nil) && yield(nil, &llm.Error{Kind: llm.ErrorKind(rep.Refused)})
				return
			}
			_ = yield(llm.ToolUse{ID: "t", Name: cmp.Or(rep.Tool, draftTool), Input: rep.Input}, nil) && yield(rep.usage(), nil) && yield(llm.Stop{Reason: llm.StopToolUse}, nil)
		}
	}
	return func(yield func(llm.Chunk, error) bool) {
		var rep recordedReply
		defer func() {
			m.mu.Lock()
			m.rec.Replies[key] = append(m.rec.Replies[key], rep)
			m.mu.Unlock()
		}()
		for c, err := range m.inner.Stream(ctx, r) {
			if err != nil {
				var refused *llm.Error
				if errors.As(err, &refused) {
					rep.Refused = string(refused.Kind)
				}
				yield(nil, err)
				return
			}
			switch c := c.(type) {
			case llm.ToolUse:
				if rep.Input == nil {
					rep.Tool, rep.Input = c.Name, c.Input
					if c.Name == draftTool {
						m.mu.Lock()
						m.last = c.Input
						m.mu.Unlock()
					}
				}
			case llm.Usage:
				rep.In, rep.Out, rep.CacheRead, rep.CacheWrite = rep.In+c.In, rep.Out+c.Out, rep.CacheRead+c.CacheRead, rep.CacheWrite+c.CacheWrite
			}
			if !yield(c, nil) {
				return
			}
		}
	}
}

// blame says which criteria of a draft keep a meant subject out: those whose removal lets it in.
func blame(engine *score.VCEngine, c findings.Criteria, fills map[string][]string, domain string) string {
	var blamed []string
	try := func(name string, mod func(c *findings.Criteria)) {
		cp := c
		cp.Match, cp.Alts = slices.Clone(c.Match), slices.Clone(c.Alts)
		mod(&cp)
		got, err := engine.Leads(cp, fills)
		if err == nil && slices.Contains(got, domain) {
			blamed = append(blamed, name)
		}
	}
	for i, m := range c.Match {
		if len(c.Match) > 1 {
			try("match "+m.Name, func(c *findings.Criteria) { c.Match = slices.Delete(slices.Clone(c.Match), i, i+1) })
		}
	}
	for i, a := range c.Alts {
		for j, ab := range a.Absent {
			try("absent "+ab.Name, func(c *findings.Criteria) {
				c.Alts[i].Absent = slices.Delete(slices.Clone(a.Absent), j, j+1)
			})
		}
		if a.Success != nil {
			try("success "+a.Success.Name, func(c *findings.Criteria) { c.Alts[i].Success = nil })
		}
	}
	if len(blamed) == 0 {
		return "no single criterion"
	}
	return strings.Join(blamed, ", ")
}

// draftEval is what a draft scoring reads: the fixture's texts, planted facts, ontology and data.
type draftEval struct {
	drafts  []score.Draft
	planted score.VCPlanted
	schema  findings.Schema
	notes   draftNotes
	engine  *score.VCEngine
	hunt    []byte
}

const draftFixtures, draftBundle = "../../tests/findings/vc/", "../sample/vc.json"

// loadDraftEval reads the fixture's texts (or those of draftsFile, when it is not empty) and its ontology and data.
func loadDraftEval(t *testing.T, draftsFile string) draftEval {
	t.Helper()
	if draftsFile == "" {
		draftsFile = draftFixtures + "drafts.json"
	}
	var e draftEval
	var err error
	e.drafts, err = score.LoadDrafts(draftsFile)
	require.NoError(t, err)
	e.planted, err = score.LoadVCPlanted(draftFixtures + "planted.json")
	require.NoError(t, err)
	e.schema, err = score.SampleSchema(draftBundle)
	require.NoError(t, err)
	var sample struct {
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
	}
	raw, err := os.ReadFile(draftBundle)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &sample))
	e.notes, err = draftNotesOf(sample.OntologyTOML, sample.MappingsTOML)
	require.NoError(t, err)
	e.engine, err = score.LoadVCEngine(draftFixtures+"vc.sql", draftBundle)
	require.NoError(t, err)
	e.hunt, err = os.ReadFile(draftFixtures + "hunt.json")
	require.NoError(t, err)
	return e
}

// ask is the prompt of a draft of text, as DraftFoundryHunt makes it over this data.
func (e draftEval) ask(text string) draftAsk {
	values := draftValues{}
	for typ, props := range e.engine.TopValues(e.schema, draftValueProps, draftValuesPerType, draftValuesShown) {
		values[typ] = map[string]valueSet{}
		for prop, held := range props {
			values[typ][prop] = valueSet{Values: held, Complete: len(held) < draftValuesShown}
		}
	}
	return draftPrompt(text, e.schema, e.notes, values)
}

// staleDrafts are the texts that cannot be replayed from the recording: the draft path is run on each against it, and a
// text is stale when any request of the path (its first call, its repair, the lookup of spellings) has no recorded
// answer. The prompt, the values the data shows, the fixture or the code that makes a later request moved since it was
// recorded.
func staleDrafts(e draftEval, rec draftRecord) []string {
	var stale []string
	for _, d := range e.drafts {
		ask := e.ask(d.Text)
		maxOut, fits := draftOutput(rec.Pricer, ask)
		model := &recorder{rec: &rec, used: map[string]int{}}
		if fits {
			_, _, _, _ = draftCriteria(context.Background(), llm.Binding{Model: model, Pricer: rec.Pricer}, ask, maxOut, 0)
		}
		if !fits || model.unanswered > 0 {
			stale = append(stale, d.ID)
		}
	}
	return stale
}

func loadDraftRecord(t *testing.T) draftRecord {
	t.Helper()
	recorded, err := os.ReadFile(draftRecordPath)
	require.NoError(t, err, "no recording: run `go run ./cmd/findings-eval drafts --live` with a provider in the environment")
	var rec draftRecord
	require.NoError(t, json.Unmarshal(recorded, &rec))
	return rec
}

const staleRecording = "the recording is of another prompt, ontology or fixture than this tree's: record it again with `go run ./cmd/findings-eval drafts --live` (a provider in the environment) and commit backend/findings/testdata/drafts/vc.json"

// The recording of the draft gate is keyed by the request, so a prompt, a value list or a fixture that moved leaves it
// answering nothing: that is named here, not left to show as a model that failed.
func TestTheDraftRecordingIsOfTheCurrentPrompt(t *testing.T) {
	rec := loadDraftRecord(t)
	require.Empty(t, staleDrafts(loadDraftEval(t, ""), rec), staleRecording)
}

func TestDraftScoring(t *testing.T) {
	mode := os.Getenv("FINDINGS_EVAL_DRAFTS")
	if mode == "" {
		t.Skip("FINDINGS_EVAL_DRAFTS names the model to score drafts with: scripted, replay or live")
	}
	// FINDINGS_EVAL_DRAFTS_FILE names another set of texts and meant sets, of the same shape, to score instead
	draftsFile := draftFixtures + "drafts.json"
	if f := os.Getenv("FINDINGS_EVAL_DRAFTS_FILE"); f != "" {
		draftsFile = f
	}
	eval := loadDraftEval(t, draftsFile)
	drafts, planted, schema, engine, hunt := eval.drafts, eval.planted, eval.schema, eval.engine, eval.hunt
	const fixtures = draftFixtures
	var err error

	binding := llm.Binding{Pricer: llm.Pricer{Input: 100, Output: 500, CacheRead: 10, CacheWrite: 125}}
	var rec *draftRecord
	label := mode
	switch mode {
	case "scripted":
	case "replay":
		recorded := loadDraftRecord(t)
		rec = &recorded
		if draftsFile == draftFixtures+"drafts.json" {
			require.Empty(t, staleDrafts(eval, recorded), staleRecording)
		}
		binding.Model, binding.Pricer, label = &recorder{rec: rec, used: map[string]int{}}, rec.Pricer, rec.Model
	case "live":
		set, err := provider.Bindings()
		require.NoError(t, err)
		rec = &draftRecord{Model: set.Label, Pricer: set.Extract.Pricer, Replies: map[string][]recordedReply{}}
		binding.Model, binding.Pricer, label = &recorder{inner: set.Extract.Model, rec: rec}, set.Extract.Pricer, set.Label
	default:
		t.Fatalf("FINDINGS_EVAL_DRAFTS is scripted, replay or live, not %q", mode)
	}
	fmt.Printf("DRAFT-MODEL %s\n", label)

	var sumR, sumP, meantR, meantP float64
	var spent int64
	meant := 0
	for _, d := range drafts {
		ask := eval.ask(d.Text)
		wait := draftRetryWait
		if mode != "live" {
			wait = 0
		}
		maxOut, fits := draftOutput(binding.Pricer, ask)
		require.True(t, fits, "the prompt fits the cap")
		var (
			res     draftResult
			cost    int64
			failure string
			refusal error
		)
		if mode == "scripted" {
			// the confirmed hunt for every text, as it is (the scorer's own check): not read against the words of the text,
			// which is what the drafting path does and the baseline is not
			res.criteria, err = findings.ParseCriteria(hunt)
			require.NoError(t, err)
			cost = binding.Pricer.Micros(llm.Usage{In: 3000, Out: 900})
		} else {
			res, cost, failure, refusal = draftCriteria(context.Background(), binding, ask, maxOut, wait)
		}
		var got []string
		status := "drafted"
		switch {
		case failure != "":
			status = "failed: " + failure
			if refusal != nil {
				status += ": " + refusal.Error()
			}
			if r, ok := binding.Model.(*recorder); ok {
				fmt.Printf("DRAFT-RAW %s %s\n", d.ID, clip(string(r.last), 20000))
			}
		case res.cannot != 0:
			status = "cannot: " + res.cannot.String()
		default:
			got, err = engine.Leads(res.criteria, schema.Fills)
			for _, line := range res.criteria.Words(findings.PlainNames{}) {
				fmt.Printf("DRAFT-WORDS %s %v %s: %s\n", d.ID, line.Role, line.Name, findings.SegmentsText(line.Segments))
			}
			for _, w := range res.warnings {
				fmt.Printf("DRAFT-WARNING %s %s\n", d.ID, w)
			}
			if err != nil {
				// the dry run of a draft the engine cannot read refuses it: it finds nothing here, and the run goes on
				status, got = "failed: the engine cannot read it: "+err.Error(), nil
			}
		}
		want := planted.WithoutDocuments(d.Answer)
		fmt.Printf("DRAFT-FOUND %s found=%v meant=%v\n", d.ID, got, want)
		if status == "drafted" {
			for _, m := range want {
				if !slices.Contains(got, m) {
					fmt.Printf("DRAFT-BLAME %s %s: %s\n", d.ID, m, blame(engine, res.criteria, schema.Fills, m))
				}
			}
		}
		r, p := score.SetScore(got, want)
		if rec, ok := binding.Model.(*recorder); ok && status == "drafted" && (r < 1 || p < 1) {
			fmt.Printf("DRAFT-RAW %s %s\n", d.ID, clip(string(rec.last), 6000))
		}
		sumR, sumP, spent = sumR+r, sumP+p, spent+cost
		if len(want) > 0 {
			meantR, meantP, meant = meantR+r, meantP+p, meant+1
		}
		fmt.Printf("DRAFT-SCORE %s recall=%.4f precision=%.4f found=%d meant=%d cost=%d status=%q\n", d.ID, r, p, len(got), len(want), cost, status)
	}
	n := float64(len(drafts))
	fmt.Printf("DRAFT-AVERAGE recall=%.4f precision=%.4f cost=%d drafts=%d\n", sumR/n, sumP/n, spent, len(drafts))
	// a text that means nothing scores 1.0 and 1.0 whatever the draft does: the mean over the texts that mean something
	// is the one that can fall
	if meant > 0 {
		fmt.Printf("DRAFT-AVERAGE-MEANT recall=%.4f precision=%.4f texts=%d vacuous=%d\n", meantR/float64(meant), meantP/float64(meant), meant, len(drafts)-meant)
	} else {
		fmt.Printf("DRAFT-AVERAGE-MEANT none texts=0 vacuous=%d\n", len(drafts))
	}

	switch mode {
	case "live":
		if draftsFile != fixtures+"drafts.json" {
			break // another set of texts is no recording of this one
		}
		out, err := json.MarshalIndent(rec, "", " ")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll("../findings/testdata/drafts", 0o755))
		require.NoError(t, os.WriteFile(draftRecordPath, append(out, '\n'), 0o644))
	case "scripted":
		if draftsFile != fixtures+"drafts.json" {
			break
		}
		// The confirmed hunt drafted for every text finds the fund's 15 leads: all of the thesis text's, none of the
		// others', which the person means to be (almost) nothing. The scorer tells that from a good draft.
		require.Less(t, sumP/n, 0.9)
		require.Less(t, sumR/n, 1.0+1e-9)
	}
}
