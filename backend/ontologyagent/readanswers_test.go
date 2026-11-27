package ontologyagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/ontologyagent/contracttest"
)

// newAnswers are answers of each new kind, as the engine writes them
// (crates/agent-server/tests/read.rs, docs/foundry-integration.md), one per
// read of everyNewRead, in order.
var newAnswers = []string{
	`{"ok":{"kind":"measures","measures":[{"measure_key":"count|Customer","identity":"count|Customer","family":"volume","types":["Customer"],` +
		`"query":{"start":{"type":"Customer","where":[],"ids":null,"text":null},"steps":[],"filters":[],"return":{"count":{"distinct_at":null}}},"more":[],` +
		`"terminal":"store","time_dependent":false,"sources":["stripe"],"requests":1,"basis":"count|Customer"}],` +
		`"preds":[{"name":"link:party_to","kind":"link","arity":2,"types":[["Customer"],["Contract"]],"derivable":false,"time_dependent":false,"terminal":"store"},` +
		`{"name":"violation:must_sign","kind":"violation","arity":1,"types":[["Contract"]],"derivable":true,"time_dependent":true,"terminal":"rust"}],` +
		`"fills":{"Contract":["set_1"],"Customer":["stripe"]},"ends":{"Contract":"2026-10-19","Customer":"2026-10-10"},"left_out":0,"refused":[]}}`,
	`{"ok":{"kind":"measures","measures":[],"preds":[],"fills":{},"ends":{},"left_out":0,` +
		`"refused":[{"measure_key":"window|Customer|nope|0","error":"Customer has no property nope"}]}}`,
	`{"ok":{"kind":"impact","opened":[{"constraint":"must_sign","severity":"warn","entities":[{"type":"Contract","id":"msa"}]}],"resolved":[],"gained":[],"lost":[]}}`,
	`{"ok":{"kind":"impact","opened":[],"resolved":[],"gained":[{"pred":"derived:unsigned","args":[{"type":"Contract","id":"msa"}]}],` +
		`"lost":[{"pred":"link:has_party","args":[{"type":"Contract","id":"msa"},{"type":"Customer","id":"scus_1"}]}]}}`,
	`{"ok":{"kind":"admit","verdicts":[{"verdict":"whole"},{"verdict":"narrowed","why":{"cause":"documents"}},` +
		`{"verdict":"refused","why":{"reason":"unseen","name":"link:nope"}}]}}`,
	`{"ok":{"kind":"sections","hits":[{"document":"contracts","section":1,"start":4,"end":9,"text":"Acme Corp signed","count":2,"has":[0,1]}],` +
		`"read":{"documents":1,"sections":3,"too_long":0,"bytes":120},"stopped":{"why":"matches","next":{"document":"contracts","section":2}}}}`,
	`{"ok":{"kind":"sections","hits":[],"read":{"documents":1,"sections":3,"too_long":0,"bytes":120}}}`,
	`{"error":{"code":"not_visible","message":"the reader holds no document","pointer":null}}`,
	`{"ok":{"kind":"spans","spans":[{"document":"contracts","section":0,"start":4,"end":7,"text":"abc"},{"document":"nope","section":0,"start":0,"end":1,"text":null}]}}`,
}

// newResult is a result of these results, by Helix requests per read.
func newResult(results []string, requests ...uint64) string {
	var total uint64
	counts := make([]string, len(results))
	for i := range results {
		var n uint64
		if i < len(requests) {
			n = requests[i]
		}
		total += n
		counts[i] = fmt.Sprint(n)
	}
	return fmt.Sprintf(`{"asked_at":"2026-10-19","results":[%s],"stats":{"instances":3,"wall_ms":7,"helix_requests":%d,"requests":[%s]}}`,
		strings.Join(results, ","), total, strings.Join(counts, ","))
}

func parseNew(t *testing.T) ReadResult {
	t.Helper()
	reads, err := ParseReads("[" + strings.Join(everyNewRead, ",") + "]")
	if err != nil {
		t.Fatal(err)
	}
	raw := newResult(newAnswers)
	if err := contracttest.Validate(t, contracttest.Schema(t, "read_result.json"), []byte(raw)); err != nil {
		t.Fatalf("the fixture does not match read_result.json: %v", err)
	}
	got, err := ParseReadResult([]byte(raw), reads, 0)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestParseReadResultTypes(t *testing.T) {
	got := parseNew(t)
	answer := func(i int) ReadAnswer {
		t.Helper()
		a, ok := got.Outcomes[i].(Answered)
		if !ok {
			t.Fatalf("read %d failed: %+v", i, got.Outcomes[i])
		}
		return a.Answer
	}
	if got.AskedAt != "2026-10-19" || got.Stats.HelixRequests != 0 || len(got.Stats.Requests) != len(newAnswers) || got.Stats.WallMS != 7 || got.Stats.Instances != 3 {
		t.Fatalf("result = %+v", got)
	}

	t.Run("measures", func(t *testing.T) {
		catalogue := answer(0).(MeasuresAnswer)
		m := catalogue.Measures[0]
		if m.Key != "count|Customer" || m.Family != FamilyVolume || m.Terminal != TerminalStore || *m.Requests != 1 || m.Basis != "count|Customer" || len(m.More) != 0 {
			t.Fatalf("measure = %+v", m)
		}
		if want := `{"start":{"type":"Customer","where":[],"ids":null,"text":null},"steps":[],"filters":[],"return":{"count":{"distinct_at":null}}}`; string(m.Query) != want {
			t.Fatalf("the query is not kept byte for byte: %s", m.Query)
		}
		if p := catalogue.Preds[1]; p.Kind != PredViolation || p.Terminal != TerminalRust || !p.TimeDependent || !p.Derivable || p.Arity != 1 {
			t.Fatalf("pred = %+v", p)
		}
		if catalogue.Fills["Customer"][0] != "stripe" || catalogue.Ends["Contract"] != "2026-10-19" || catalogue.LeftOut != 0 {
			t.Fatalf("catalogue = %+v", catalogue)
		}
		keys := answer(1).(MeasuresAnswer)
		if len(keys.Measures)+len(keys.Preds) != 0 || keys.Refused[0].Key != "window|Customer|nope|0" {
			t.Fatalf("keys = %+v", keys)
		}
	})

	t.Run("impact", func(t *testing.T) {
		opened := answer(2).(ImpactAnswer)
		if b := opened.Opened[0]; b.Constraint != "must_sign" || b.Severity != SeverityWarn || b.Entities[0] != (EntityRef{Type: "Contract", ID: "msa"}) {
			t.Fatalf("opened = %+v", opened)
		}
		flipped := answer(3).(ImpactAnswer)
		if flipped.Gained[0].Pred != "derived:unsigned" || len(flipped.Lost[0].Args) != 2 || len(flipped.Opened)+len(flipped.Resolved) != 0 {
			t.Fatalf("flipped = %+v", flipped)
		}
	})

	t.Run("admit", func(t *testing.T) {
		v := answer(4).(AdmitAnswer).Verdicts
		if _, ok := v[0].(VerdictWhole); !ok {
			t.Fatalf("verdict 0 = %#v", v[0])
		}
		if n, ok := v[1].(VerdictNarrowed); !ok || n.Why != (NarrowedDocuments{}) {
			t.Fatalf("verdict 1 = %#v", v[1])
		}
		if r, ok := v[2].(VerdictRefused); !ok || r.Why != (RefusedUnseen{Name: "link:nope"}) {
			t.Fatalf("verdict 2 = %#v", v[2])
		}
	})

	t.Run("sections", func(t *testing.T) {
		found := answer(5).(SectionsAnswer)
		h := found.Hits[0]
		if h.Document != "contracts" || h.Section != 1 || h.Start != 4 || h.End != 9 || h.Text != "Acme Corp signed" || h.Count != 2 || len(h.Has) != 2 {
			t.Fatalf("hit = %+v", h)
		}
		if found.Read.Bytes != 120 || found.Stopped == nil || found.Stopped.Why != StopMatches || found.Stopped.Next != (SectionRef{Document: "contracts", Section: 2}) {
			t.Fatalf("found = %+v", found)
		}
		whole := answer(6).(SectionsAnswer)
		if whole.Stopped != nil || len(whole.Hits) != 0 {
			t.Fatalf("whole = %+v", whole)
		}
		spans := answer(8).(SpansAnswer).Spans
		if *spans[0].Text != "abc" || spans[1].Text != nil || spans[1].Document != "nope" {
			t.Fatalf("spans = %+v", spans)
		}
	})

	t.Run("failures are typed", func(t *testing.T) {
		f, ok := got.Outcomes[7].(Failed)
		if !ok || f.Failure.Code != ReadNotVisible || f.Failure.Pointer != nil {
			t.Fatalf("outcome 7 = %+v", got.Outcomes[7])
		}
	})
}

// Every verdict, narrowing and refusal the engine writes (crates/mapping's
// View::verdict) reads back as its own variant.
func TestParseVerdicts(t *testing.T) {
	for raw, want := range map[string]Verdict{
		`{"verdict":"whole"}`: VerdictWhole{},
		`{"verdict":"narrowed","why":{"cause":"rows","source":"stripe"}}`:                  VerdictNarrowed{NarrowedRows{Source: "stripe"}},
		`{"verdict":"narrowed","why":{"cause":"documents"}}`:                               VerdictNarrowed{NarrowedDocuments{}},
		`{"verdict":"narrowed","why":{"cause":"enrichment"}}`:                              VerdictNarrowed{NarrowedEnrichment{}},
		`{"verdict":"narrowed","why":{"cause":"withheld","type":"Customer","prop":"x"}}`:   VerdictNarrowed{NarrowedWithheld{Type: "Customer", Prop: "x"}},
		`{"verdict":"narrowed","why":{"cause":"partial","item":"Invoice"}}`:                VerdictNarrowed{NarrowedPartial{Item: "Invoice"}},
		`{"verdict":"refused","why":{"reason":"unseen","name":"Customer.nope"}}`:           VerdictRefused{RefusedUnseen{Name: "Customer.nope"}},
		`{"verdict":"refused","why":{"reason":"withheld","type":"Customer","prop":"x"}}`:   VerdictRefused{RefusedWithheld{Type: "Customer", Prop: "x"}},
		`{"verdict":"refused","why":{"reason":"partly","pointer":"/start","message":"m"}}`: VerdictRefused{RefusedPartly{Pointer: "/start", Message: "m"}},
	} {
		got, err := parseVerdict(json.RawMessage(raw))
		if err != nil || got != want {
			t.Errorf("%s = %#v, %v; want %#v", raw, got, err, want)
		}
	}
	for name, raw := range map[string]string{
		"an unknown verdict":            `{"verdict":"maybe"}`,
		"a whole with a why":            `{"verdict":"whole","why":{"cause":"documents"}}`,
		"a narrowed with no why":        `{"verdict":"narrowed"}`,
		"an unknown cause":              `{"verdict":"narrowed","why":{"cause":"mood"}}`,
		"a cause missing its field":     `{"verdict":"narrowed","why":{"cause":"rows"}}`,
		"a cause with a field to spare": `{"verdict":"narrowed","why":{"cause":"documents","source":"s"}}`,
		"a refused with no why":         `{"verdict":"refused"}`,
		"an unknown reason":             `{"verdict":"refused","why":{"reason":"rude"}}`,
		"a reason missing its field":    `{"verdict":"refused","why":{"reason":"partly","pointer":"/a"}}`,
		"a verdict with an extra":       `{"verdict":"whole","note":"x"}`,
	} {
		if v, err := parseVerdict(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: parsed as %#v", name, v)
		}
	}
}

// What the agent says about a read that has no answer keeps its class: the
// caps a read ran into, a reader that may not ask, a read the version can't
// answer.
func TestParseReadResultFailures(t *testing.T) {
	reads, err := ParseReads(`[{"query":{"start":{"type":"A"},"return":{"count":{}}}},{"impact":{"change":{"unset":[{"entity":{"type":"A","id":"a"},"prop":"p"}]},"watch":"constraints"}},{"measures":{}},{"sections":{"text":"a","scope":{"set":"s"}}}]`)
	if err != nil {
		t.Fatal(err)
	}
	failures := []string{
		`{"error":{"code":"too_broad","message":"31,000 matches","limit":20000,"count":31000}}`,
		`{"error":{"code":"budget","message":"past helix_requests","limit":2000}}`,
		`{"error":{"code":"not_visible","message":"measures need the whole load"}}`,
		`{"error":{"code":"hub","message":"a list past per_list","limit":10000}}`,
	}
	got, err := ParseReadResult([]byte(newResult(failures)), reads, 2000)
	if err != nil {
		t.Fatal(err)
	}
	want := []ReadFailure{
		{Code: ReadTooBroad, Message: "31,000 matches", Limit: 20000, Count: 31000},
		{Code: ReadBudgetExceeded, Message: "past helix_requests", Limit: 2000},
		{Code: ReadNotVisible, Message: "measures need the whole load"},
		{Code: ReadHub, Message: "a list past per_list", Limit: 10000},
	}
	for i, w := range want {
		if f, ok := got.Outcomes[i].(Failed); !ok || f.Failure != w {
			t.Errorf("outcome %d = %+v, want %+v", i, got.Outcomes[i], w)
		}
	}
}

func TestParseReadResultRefusals(t *testing.T) {
	reads, err := ParseReads("[" + strings.Join(everyNewRead, ",") + "]")
	if err != nil {
		t.Fatal(err)
	}
	with := func(i int, answer string) string {
		results := append([]string(nil), newAnswers...)
		results[i] = answer
		return newResult(results)
	}
	measure := func(edit string) string {
		return strings.Replace(newAnswers[0], edit, "", 1)
	}
	for name, raw := range map[string]string{
		"an unknown read kind":          with(0, `{"ok":{"kind":"forecast","measures":[]}}`),
		"a measures to an impact read":  with(2, newAnswers[0]),
		"sections for a replay":         with(8, newAnswers[6]),
		"spans for a search":            with(5, newAnswers[8]),
		"a measures with a field":       with(0, strings.Replace(newAnswers[0], `"left_out":0`, `"left_out":0,"extra":1`, 1)),
		"a measures with no refused":    with(0, measure(`,"refused":[]`)),
		"a measures with no ends":       with(0, strings.Replace(newAnswers[0], `"ends":{"Contract":"2026-10-19","Customer":"2026-10-10"},`, "", 1)),
		"a measure of another family":   with(0, strings.Replace(newAnswers[0], `"volume"`, `"vibes"`, 1)),
		"a measure of another terminal": with(0, strings.Replace(newAnswers[0], `"store","time_dependent":false,"sources"`, `"cloud","time_dependent":false,"sources"`, 1)),
		"a measure with no basis":       with(0, strings.Replace(newAnswers[0], `"basis":"count|Customer"`, `"basis":""`, 1)),
		"a pred of another kind":        with(0, strings.Replace(newAnswers[0], `"kind":"link"`, `"kind":"edge"`, 1)),
		"an impact of another severity": with(2, strings.Replace(newAnswers[2], `"warn"`, `"loud"`, 1)),
		"an impact with no lost":        with(2, strings.Replace(newAnswers[2], `,"lost":[]`, "", 1)),
		"an impact with a field":        with(2, strings.Replace(newAnswers[2], `"lost":[]`, `"lost":[],"cost":1`, 1)),
		"an admit with no verdicts":     with(4, `{"ok":{"kind":"admit"}}`),
		"an admit of a verdict unknown": with(4, `{"ok":{"kind":"admit","verdicts":[{"verdict":"perhaps"}]}}`),
		"a hit of a backwards span":     with(5, strings.Replace(newAnswers[5], `"start":4,"end":9`, `"start":9,"end":4`, 1)),
		"a hit with no has":             with(5, strings.Replace(newAnswers[5], `,"has":[0,1]`, "", 1)),
		"a stop for another reason":     with(5, strings.Replace(newAnswers[5], `"matches"`, `"boredom"`, 1)),
		"a search with no read":         with(6, `{"ok":{"kind":"sections","hits":[]}}`),
		"spans with a field":            with(8, strings.Replace(newAnswers[8], `"text":"abc"`, `"text":"abc","extra":1`, 1)),
		"a result with a field":         strings.Replace(newResult(newAnswers), `"asked_at"`, `"extra":1,"asked_at"`, 1),
		"stats with a field":            strings.Replace(newResult(newAnswers), `"wall_ms":7`, `"wall_ms":7,"cpu":1`, 1),
	} {
		if _, err := ParseReadResult([]byte(raw), reads, 0); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// A request is held to the Helix requests it was allowed: the engine refuses
// the read that would send one more, so reads past the cap are not a result
// it wrote, and reads that read nothing from the graph sent none.
func TestParseReadResultHelixRequests(t *testing.T) {
	reads, err := ParseReads(`[{"query":{"start":{"type":"A"},"return":{"count":{}}}},{"measures":{}},{"admit":{"items":[{"view":{}}]}}]`)
	if err != nil {
		t.Fatal(err)
	}
	count := `{"ok":{"kind":"query","query_echo":{},"result":{"kind":"count","count":1},"stats":{}}}`
	measures := `{"ok":{"kind":"measures","measures":[],"preds":[],"fills":{},"ends":{},"left_out":0,"refused":[]}}`
	admit := `{"ok":{"kind":"admit","verdicts":[{"verdict":"whole"}]}}`
	results := []string{count, measures, admit}
	parse := func(raw string, max uint64) error {
		_, err := ParseReadResult([]byte(raw), reads, max)
		return err
	}
	if err := parse(newResult(results, 2000), 2000); err != nil {
		t.Fatalf("a read at its cap: %v", err)
	}
	if err := parse(newResult(results, 2001), 2000); err == nil {
		t.Error("a read past its cap parsed")
	}
	if err := parse(newResult(results, 6000), 0); err != nil {
		t.Errorf("the default cap is %d: %v", DefaultHelixRequests, err)
	}
	if err := parse(newResult(results, DefaultHelixRequests+1), 0); err == nil {
		t.Error("a read past the default cap parsed")
	}
	// The call's own checks are not metered: the total may pass the cap while
	// the reads stay within it.
	unmetered := strings.Replace(newResult(results, 1500), `"helix_requests":1500`, `"helix_requests":3000`, 1)
	if err := parse(unmetered, 2000); err != nil {
		t.Errorf("a total past the cap, its reads within it: %v", err)
	}
	// Each read within the cap, the reads together past it.
	twoQueries, err := ParseReads(`[{"query":{"start":{"type":"A"},"return":{"count":{}}}},{"query":{"start":{"type":"A"},"return":{"count":{}}}}]`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseReadResult([]byte(newResult([]string{count, count}, 1500, 1500)), twoQueries, 2000); err == nil {
		t.Error("reads that together sent past the cap parsed")
	}
	for _, kind := range []int{1, 2} {
		counts := []uint64{0, 0, 0}
		counts[kind] = 1
		if err := parse(newResult(results, counts...), 2000); err == nil {
			t.Errorf("read %d sent a Helix request and parsed", kind)
		}
	}
	// A failed read is held to the cap too.
	failed := newResult([]string{`{"error":{"code":"budget","message":"m","limit":2000}}`, measures, admit}, 2001)
	if err := parse(failed, 2000); err == nil {
		t.Error("a failed read past its cap parsed")
	}
}

func ExampleParseReadResult() {
	reads, _ := NewReads(
		AdmitRead{Items: []json.RawMessage{json.RawMessage(`{"view":{}}`), json.RawMessage(`{"entity":{"type":"Nope","id":"x"}}`)}},
	)
	result := `{"asked_at":"2026-10-19","results":[{"ok":{"kind":"admit","verdicts":[` +
		`{"verdict":"whole"},{"verdict":"refused","why":{"reason":"unseen","name":"Nope"}}]}}],` +
		`"stats":{"instances":0,"wall_ms":1,"helix_requests":0,"requests":[0]}}`
	got, err := ParseReadResult([]byte(result), reads, 0)
	if err != nil {
		panic(err)
	}
	for _, v := range got.Outcomes[0].(Answered).Answer.(AdmitAnswer).Verdicts {
		fmt.Printf("%T\n", v)
	}
	_, err = ParseReadResult([]byte(strings.Replace(result, `"admit"`, `"impact"`, 1)), reads, 0)
	fmt.Println(errors.Unwrap(err) == nil, err)
	// Output:
	// ontologyagent.VerdictWhole
	// ontologyagent.VerdictRefused
	// false read result 0: a "impact" answer to a admit read
}
