package engine

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/ontology/engine/contracttest"
)

// fp is a fingerprint of hex digit d.
func fp(d string) string { return strings.Repeat(d, 64) }

// unmatchedFinding is an unmatched finding of canonical, backed by count
// reviews from sources documents with examples of these documents, spelled
// as spellings (none: canonical alone), and its route proposal, gathered
// when a spelling isn't canonical, as a 4.8.0 agent writes them.
func unmatchedFinding(fingerprint, canonical string, count, sources int, docs []string, spellings ...string) string {
	var examples []string
	for _, d := range docs {
		examples = append(examples, fmt.Sprintf(`{"doc_id":%q,"quote":"Acme supplies Helio"}`, d))
	}
	if len(spellings) == 0 {
		spellings = []string{canonical}
	}
	spelled, _ := json.Marshal(spellings)
	gathered := slices.ContainsFunc(spellings, func(s string) bool { return s != canonical })
	return fmt.Sprintf(`{"fingerprint":%q,"signal":{"kind":"unmatched","canonical":%q,"spellings":%s,"set":"set_1","backing":{"count":%d,"sources":%d,"examples":[%s]}},
"proposal":{"proposal":"route","set":"set_1","links":["supplies"],"target":{"count":"unmatched","canonicals":[%q]},"gathered":%t}}`,
		fingerprint, canonical, spelled, count, sources, strings.Join(examples, ","), canonical, gathered)
}

const rowsFinding = `{"fingerprint":"` + "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc" + `","signal":{"kind":"row_errors","mapping":"people",
"errors":{"count":3,"examples":["row 4"]}},"proposal":{"proposal":"draft","brief":{"brief":"mapping","mapping":"people"},"target":{"count":"row_errors","mapping":"people"},"origin":"finding"}}`

// done is a done result holding findings, mined as given.
func done(mined string, findings ...string) string {
	return fmt.Sprintf(`{"outcome":"done","findings":[%s],"mined":%s,"rows":"measured","documents":2,"unread":0,"new_link_support":{"docs":7,"quotes":7}}`,
		strings.Join(findings, ","), mined)
}

const complete = `{"mined":"complete"}`

func TestAuditRequestContract(t *testing.T) {
	schema := contracttest.Schema(t, "audit_request.json")
	base := AuditRequest{
		RequestID: "run:0", Database: "tenant", Load: "load_01", OntologyTOML: "version = \"v1\"\n", OntologyVersion: "foundry-v3",
		MappingsTOML: "version = \"v1\"\n", Helix: HelixTarget{URL: "http://127.0.0.1:7001", Token: "t", MaxRequestBytes: 1 << 20, TimeoutSecs: 30},
		DocIDs: []string{"doc_1", "doc_2"},
	}
	withRows := base
	withRows.DocIDs = []string{}
	withRows.Rows = &AuditRows{RowErrors: []AuditMappingErrors{{Mapping: "people", Count: 2, Examples: []string{"row 4"}}}, SourceDrift: []AuditMappingDrift{}}
	fill := base
	fill.DocumentsFor = []AuditDocumentsFor{{Set: "set_1", Spellings: []string{"mentors", "mentor_of"}}}
	for name, req := range map[string]AuditRequest{"a page": base, "rows alone": withRows, "a fill's documents": fill} {
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := contracttest.Validate(t, schema, body); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, body)
		}
		if name == "a page" && strings.Contains(string(body), `"rows"`) {
			t.Fatalf("a page without rows sends them: %s", body)
		}
	}
}

func TestDecodeAuditResult(t *testing.T) {
	schema := contracttest.Schema(t, "audit_result.json")
	gathered := unmatchedFinding(fp("a"), "date_of_death", 2, 2, []string{"d1", "d2"}, "date_of_death", "date_of_death_no_link")
	valid := map[string]string{
		"complete":      done(complete, unmatchedFinding(fp("a"), "supplier_of", 2, 2, []string{"d1", "d2"}), rowsFinding),
		"gathered":      done(complete, gathered),
		"cut":           done(`{"mined":"cut","kinds":["unresolved"]}`),
		"load_unknown":  `{"outcome":"load_unknown"}`,
		"load_mismatch": `{"outcome":"load_mismatch","stored_version":"foundry-v2"}`,
	}
	for name, raw := range valid {
		if err := contracttest.Validate(t, schema, []byte(raw)); err != nil {
			t.Fatalf("%s isn't the contract's: %v", name, err)
		}
	}
	r, err := DecodeAuditResult([]byte(valid["complete"]))
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != AuditDone || r.Cut != nil || !r.RowsMeasured || len(r.Findings) != 2 {
		t.Fatalf("complete = %+v", r)
	}
	if f := r.Findings[0]; f.Fingerprint != fp("a") || f.Kind != "unmatched" || f.backing == nil || f.backing.Count != 2 || f.backing.Sources != 2 {
		t.Fatalf("unmatched = %+v", f)
	}
	if f := r.Findings[1]; f.Kind != "row_errors" || f.backing != nil || f.rowSupport() != 3 {
		t.Fatalf("rows = %+v", f)
	}
	if r, err = DecodeAuditResult([]byte(valid["cut"])); err != nil || len(r.Cut) != 1 || r.Cut[0] != "unresolved" {
		t.Fatalf("cut = %+v, %v", r, err)
	}
	if r, err = DecodeAuditResult([]byte(valid["load_unknown"])); err != nil || r.Outcome != AuditLoadUnknown {
		t.Fatalf("load_unknown = %+v, %v", r, err)
	}
	if r, err = DecodeAuditResult([]byte(valid["load_mismatch"])); err != nil || r.StoredVersion != "foundry-v2" {
		t.Fatalf("load_mismatch = %+v, %v", r, err)
	}
	unmeasured := strings.Replace(valid["cut"], `"rows":"measured"`, `"rows":"unmeasured"`, 1)
	if r, err = DecodeAuditResult([]byte(unmeasured)); err != nil || r.RowsMeasured {
		t.Fatalf("unmeasured = %+v, %v", r, err)
	}

	// 4.8.0's spellings, a route's gathered and a draft's origin are kept
	// as sent, and so are a later contract's fields and kinds, not refused.
	later := done(complete,
		strings.Replace(gathered, `"set":"set_1",`, `"set":"set_1","later":1,`, 1),
		`{"fingerprint":"`+fp("d")+`","signal":{"kind":"held","link":"ceo_of","backing":{"count":2,"sources":2,"examples":[]}},"proposal":{"proposal":"draft","origin":"asked","brief":{"brief":"description","link":"ceo_of"},"target":{"count":"facts","link":"ceo_of"}},"later":true}`)
	r, err = DecodeAuditResult([]byte(later))
	if err != nil {
		t.Fatal(err)
	}
	var sums AuditSums
	if err := sums.Add(r.Findings); err != nil {
		t.Fatal(err)
	}
	seen, err := sums.Seen()
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{`"spellings":["date_of_death","date_of_death_no_link"]`, `"gathered":true`, `"later":1`} {
		if !strings.Contains(string(seen[0].Finding), kept) {
			t.Fatalf("%s lost: %s", kept, seen[0].Finding)
		}
	}
	if seen[1].Kind != "held" || !strings.Contains(string(seen[1].Finding), `"later":true`) || !strings.Contains(string(seen[1].Finding), `"origin":"asked"`) {
		t.Fatalf("a later kind = %+v", seen[1])
	}

	for name, raw := range map[string]string{
		"not json":                    `{`,
		"another outcome":             `{"outcome":"busy"}`,
		"a mismatch with no version":  `{"outcome":"load_mismatch"}`,
		"no findings":                 `{"outcome":"done","mined":{"mined":"complete"},"rows":"measured"}`,
		"no mined":                    `{"outcome":"done","findings":[],"rows":"measured"}`,
		"another mined":               done(`{"mined":"partly"}`),
		"a cut of nothing":            done(`{"mined":"cut","kinds":[]}`),
		"a short fingerprint":         done(complete, strings.Replace(rowsFinding, fp("c"), "cc", 1)),
		"an uppercase fingerprint":    done(complete, strings.Replace(rowsFinding, fp("c"), fp("C"), 1)),
		"no signal":                   done(complete, `{"fingerprint":"`+fp("a")+`","proposal":null}`),
		"no kind":                     done(complete, `{"fingerprint":"`+fp("a")+`","signal":{"mapping":"m"},"proposal":null}`),
		"a kind too long to store":    done(complete, `{"fingerprint":"`+fp("a")+`","signal":{"kind":"`+strings.Repeat("k", 33)+`"},"proposal":null}`),
		"a backing of nothing":        done(complete, unmatchedFinding(fp("a"), "x", 0, 1, nil)),
		"a backing of no documents":   done(complete, unmatchedFinding(fp("a"), "x", 1, 0, nil)),
		"a backing that isn't one":    done(complete, `{"fingerprint":"`+fp("a")+`","signal":{"kind":"unmatched","backing":3},"proposal":null}`),
		"a finding that isn't object": done(complete, `3`),
	} {
		if _, err := DecodeAuditResult([]byte(raw)); err == nil {
			t.Fatalf("%s was read", name)
		}
	}
}

func TestAuditSums(t *testing.T) {
	docs := func(from, n int) []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("d%03d", from+i))
		}
		return out
	}
	page := func(findings ...string) []AuditFinding {
		t.Helper()
		r, err := DecodeAuditResult([]byte(done(complete, findings...)))
		if err != nil {
			t.Fatal(err)
		}
		return r.Findings
	}
	var sums AuditSums
	for _, p := range [][]AuditFinding{
		page(unmatchedFinding(fp("a"), "supplier_of", 15, 12, docs(0, 12)), rowsFinding),
		page(unmatchedFinding(fp("b"), "ceo_of", 2, 2, docs(100, 2))),
		page(unmatchedFinding(fp("a"), "supplier_of", 10, 9, docs(200, 9), "supplier_of_parts", "supplier_of")),
	} {
		if err := sums.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	if sums.Len() != 3 {
		t.Fatalf("sums hold %d findings", sums.Len())
	}
	seen, err := sums.Seen()
	if err != nil {
		t.Fatal(err)
	}
	if seen[0].Fingerprint != fp("a") || seen[1].Fingerprint != fp("c") || seen[2].Fingerprint != fp("b") {
		t.Fatalf("not in the order first found: %v", seen)
	}
	a := seen[0]
	if a.Support != 25 || a.Sources != 21 {
		t.Fatalf("summed = %d reviews, %d documents", a.Support, a.Sources)
	}
	var finding struct {
		Signal struct {
			Spellings []string `json:"spellings"`
			Backing   struct {
				Count    int `json:"count"`
				Sources  int `json:"sources"`
				Examples []struct {
					DocID string `json:"doc_id"`
				} `json:"examples"`
			} `json:"backing"`
		} `json:"signal"`
		Proposal struct {
			Proposal string `json:"proposal"`
			Gathered bool   `json:"gathered"`
		} `json:"proposal"`
	}
	if err := json.Unmarshal(a.Finding, &finding); err != nil {
		t.Fatal(err)
	}
	b := finding.Signal.Backing
	if b.Count != 25 || b.Sources != 21 || len(b.Examples) != MaxAuditExamples || b.Examples[0].DocID != "d000" || b.Examples[12].DocID != "d200" {
		t.Fatalf("backing = %+v", b)
	}
	// The first page's route wasn't gathered, the third's was: the sum's is.
	if strings.Join(finding.Signal.Spellings, ",") != "supplier_of,supplier_of_parts" || finding.Proposal.Proposal != "route" ||
		!finding.Proposal.Gathered {
		t.Fatalf("finding = %+v", finding)
	}
	if seen[1].Kind != "row_errors" || seen[1].Support != 3 || seen[1].Sources != 0 {
		t.Fatalf("rows = %+v", seen[1])
	}

	// Each stays the contract's finding.
	var findings []string
	for _, s := range seen {
		findings = append(findings, string(s.Finding))
	}
	if err := contracttest.Validate(t, contracttest.Schema(t, "audit_result.json"), []byte(done(complete, findings...))); err != nil {
		t.Fatal(err)
	}

	if err := sums.Add(page(strings.Replace(rowsFinding, `"kind":"row_errors"`, `"kind":"source_drift"`, 1))); err == nil {
		t.Fatal("one fingerprint of two kinds was summed")
	}
	if err := sums.Add(page(`{"fingerprint":"` + fp("a") + `","signal":{"kind":"unmatched","canonical":"supplier_of"},"proposal":null}`)); err == nil {
		t.Fatal("one fingerprint backed and not was summed")
	}
}

// A finding one document backs is held thin, its counts and spellings
// alone, until a page backs it with a second: then it is whole, from that
// page's finding, its examples that page's, with the thin sum's counts and
// every page's spellings. One still thin isn't seen, so neither stored nor
// shown.
func TestAuditSumsThin(t *testing.T) {
	page := func(findings ...string) []AuditFinding {
		t.Helper()
		r, err := DecodeAuditResult([]byte(done(complete, findings...)))
		if err != nil {
			t.Fatal(err)
		}
		return r.Findings
	}
	var sums AuditSums
	for _, p := range [][]AuditFinding{
		page(unmatchedFinding(fp("a"), "supplier_of", 3, 1, []string{"d000", "d009"}, "supplier_of_parts"),
			unmatchedFinding(fp("b"), "ceo_of", 1, 1, []string{"d001"})),
		page(rowsFinding),
	} {
		if err := sums.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	if a := sums.by[fp("a")]; !a.thin() || len(a.backing.Examples) != 0 || a.signal != nil || a.backing.Count != 3 || a.backing.Sources != 1 ||
		string(a.spellings) != `["supplier_of_parts"]` {
		t.Fatalf("a one-document finding is held as more than its counts and spellings: %+v", a)
	}
	if err := sums.Add(page(unmatchedFinding(fp("a"), "supplier_of", 2, 1, []string{"d100"}, "supplier_of", "vendor_of"))); err != nil {
		t.Fatal(err)
	}
	if sums.Len() != 3 {
		t.Fatalf("sums hold %d findings", sums.Len())
	}
	seen, err := sums.Seen()
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0].Fingerprint != fp("a") || seen[1].Fingerprint != fp("c") {
		t.Fatalf("seen = %v, want a, now backed by two documents, and the rows", seen)
	}
	var finding struct {
		Signal struct {
			Canonical string   `json:"canonical"`
			Spellings []string `json:"spellings"`
			Backing   struct {
				Count    int `json:"count"`
				Sources  int `json:"sources"`
				Examples []struct {
					DocID string `json:"doc_id"`
				} `json:"examples"`
			} `json:"backing"`
		} `json:"signal"`
		Proposal struct {
			Proposal string `json:"proposal"`
			Gathered bool   `json:"gathered"`
		} `json:"proposal"`
	}
	if err := json.Unmarshal(seen[0].Finding, &finding); err != nil {
		t.Fatal(err)
	}
	b := finding.Signal.Backing
	if seen[0].Support != 5 || seen[0].Sources != 2 || b.Count != 5 || b.Sources != 2 || len(b.Examples) != 1 || b.Examples[0].DocID != "d100" {
		t.Fatalf("a = %+v, backing %+v", seen[0], b)
	}
	// The first document's spelling is kept with the second's: a person
	// reads every form, and a dismissal holds for the forms it saw. The
	// route is gathered, as the spellings say.
	if finding.Signal.Canonical != "supplier_of" || strings.Join(finding.Signal.Spellings, ",") != "supplier_of,supplier_of_parts,vendor_of" ||
		finding.Proposal.Proposal != "route" || !finding.Proposal.Gathered {
		t.Fatalf("finding = %+v", finding)
	}
	if err := contracttest.Validate(t, contracttest.Schema(t, "audit_result.json"), []byte(done(complete, string(seen[0].Finding)))); err != nil {
		t.Fatal(err)
	}
	// A thin sum is still checked: one fingerprint, one kind.
	if err := sums.Add(page(strings.Replace(unmatchedFinding(fp("b"), "ceo_of", 1, 1, nil), `"kind":"unmatched"`, `"kind":"unresolved"`, 1))); err == nil {
		t.Fatal("a thin finding of two kinds was summed")
	}
}

// A route's gathered is recomputed from the signal, never trusted as sent;
// anything else is as sent.
func TestRegathered(t *testing.T) {
	signal := func(spellings string) map[string]json.RawMessage {
		s := map[string]json.RawMessage{"canonical": json.RawMessage(`"supplier_of"`)}
		if spellings != "" {
			s["spellings"] = json.RawMessage(spellings)
		}
		return s
	}
	route := `{"proposal":"route","set":"s","links":["supplies"],"gathered":%t}`
	for _, c := range []struct {
		proposal, spellings string
		gathered            bool
	}{
		{fmt.Sprintf(route, false), `["supplier_of","supplier_of_parts"]`, true},
		{fmt.Sprintf(route, true), `["supplier_of"]`, false},
	} {
		var got struct {
			Gathered *bool    `json:"gathered"`
			Links    []string `json:"links"`
		}
		if err := json.Unmarshal(regathered(json.RawMessage(c.proposal), signal(c.spellings)), &got); err != nil || got.Gathered == nil ||
			*got.Gathered != c.gathered || len(got.Links) != 1 {
			t.Fatalf("%s with %s = %+v, %v", c.proposal, c.spellings, got, err)
		}
	}
	for _, kept := range []struct{ proposal, spellings string }{
		{`{"proposal":"draft","brief":{"brief":"mapping","mapping":"m"},"origin":"finding"}`, `["supplier_of","x"]`},
		{`null`, `["supplier_of","x"]`},
		{fmt.Sprintf(route, true), ""},
		{fmt.Sprintf(route, true), `3`},
	} {
		if got := string(regathered(json.RawMessage(kept.proposal), signal(kept.spellings))); got != kept.proposal {
			t.Fatalf("%s with %q = %s, want it as sent", kept.proposal, kept.spellings, got)
		}
	}
}

func TestAuditRowSupport(t *testing.T) {
	for raw, want := range map[string]int64{
		`{"kind":"row_errors","errors":{"count":4,"examples":[]}}`:                4,
		`{"kind":"source_drift","drift":{"added":["email"],"removed":["a","b"]}}`: 3,
		`{"kind":"later"}`: 1,
	} {
		var signal map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &signal); err != nil {
			t.Fatal(err)
		}
		if got := (&AuditFinding{signal: signal}).rowSupport(); got != want {
			t.Fatalf("%s: support %d, want %d", raw, got, want)
		}
	}
}

func TestUnionSpellings(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{`["b","a"]`, `["c","a"]`, `["a","b","c"]`},
		{`3`, `["a"]`, `["a"]`},
		{`["a"]`, `3`, `["a"]`},
	} {
		if got := string(unionSpellings(json.RawMessage(c.a), json.RawMessage(c.b))); got != c.want {
			t.Fatalf("%s ∪ %s = %s, want %s", c.a, c.b, got, c.want)
		}
	}
}

func TestIngestRowErrors(t *testing.T) {
	report := func(mappings string) json.RawMessage {
		return json.RawMessage(`{"ingest":{"status":"done","report":{"mappings":[` + mappings + `],"created":{"sweep":"swept"}}}}`)
	}
	pass := func(count int, examples ...string) string {
		encoded, _ := json.Marshal(examples)
		return fmt.Sprintf(`{"loaded":1,"row_errors":{"count":%d,"examples":%s}}`, count, encoded)
	}
	rows := IngestRowErrors(report(`{"mapping":"people","create":` + pass(2, "row 4", "row 9", "row 12") + `,"resolve":` + pass(0) + `},` +
		`{"mapping":"offices","create":` + pass(0) + `,"resolve":` + pass(1, "row 3") + `}`))
	if rows == nil || len(rows.RowErrors) != 2 || len(rows.SourceDrift) != 0 {
		t.Fatalf("rows = %+v", rows)
	}
	if e := rows.RowErrors[0]; e.Mapping != "people" || e.Count != 2 || len(e.Examples) != 2 {
		t.Fatalf("people = %+v: examples are clipped to the count", e)
	}
	if e := rows.RowErrors[1]; e.Mapping != "offices" || e.Count != 1 || e.Examples[0] != "row 3" {
		t.Fatalf("offices = %+v", e)
	}
	if clean := IngestRowErrors(report(`{"mapping":"people","create":` + pass(0) + `,"resolve":` + pass(0) + `}`)); clean == nil || len(clean.RowErrors) != 0 {
		t.Fatalf("a clean report = %+v, want measured and empty", clean)
	}
	for name, raw := range map[string]string{
		"cut to its status":   `{"ingest":{"status":"done"}}`,
		"no ingest":           `{"extract":{"status":"done"}}`,
		"an ingest not done":  `{"ingest":{"status":"cancelled","report":{"mappings":[]}}}`,
		"a pass with no rows": string(report(`{"mapping":"people","create":{"loaded":1},"resolve":` + pass(0) + `}`)),
		"not json":            `{`,
	} {
		if rows := IngestRowErrors(json.RawMessage(raw)); rows != nil {
			t.Fatalf("%s: rows %+v, want unmeasured", name, rows)
		}
	}
}

// What a report cut to its status keeps of an ingest's row errors is read as
// the whole report's: every mapping's count in each pass that left rows out,
// with fewer and shorter texts.
func TestKeptRowErrors(t *testing.T) {
	long := strings.Repeat("é", 400)
	pass := func(count int, examples ...string) string {
		encoded, _ := json.Marshal(examples)
		return fmt.Sprintf(`{"loaded":1,"row_errors":{"count":%d,"examples":%s},"reviews":{"unresolved":{"count":4,"examples":["x"]}}}`, count, encoded)
	}
	result := json.RawMessage(`{"status":"done","report":{"mappings":[` +
		`{"mapping":"people","source":"src_1","create":` + pass(9, long, "b", "c", "d") + `,"resolve":` + pass(1, "e") + `},` +
		`{"mapping":"offices","source":"src_2","create":` + pass(0) + `,"resolve":` + pass(0) + `},` +
		`{"mapping":"visits","source":"src_3","create":` + pass(0) + `,"resolve":` + pass(2, "f") + `}]}}`)
	read := func(kept json.RawMessage) *AuditRows {
		t.Helper()
		return IngestRowErrors(json.RawMessage(`{"ingest":{"status":"done","report":` + string(kept) + `}}`))
	}
	kept := KeptRowErrors(result, 3)
	if strings.Contains(string(kept), "offices") {
		t.Fatalf("kept a mapping that left nothing out: %s", kept)
	}
	rows := read(kept)
	if rows == nil || len(rows.RowErrors) != 3 || rows.RowErrors[2].Mapping != "visits" {
		t.Fatalf("rows = %+v", rows)
	}
	if e := rows.RowErrors[0]; e.Mapping != "people" || e.Count != 9 || len(e.Examples) != 3 ||
		e.Examples[0] != strings.Repeat("é", 299)+"…" || e.Examples[1] != "b" {
		t.Fatalf("create = %+v", e)
	}
	if e := rows.RowErrors[1]; e.Count != 1 || e.Examples[0] != "e" {
		t.Fatalf("resolve = %+v", e)
	}
	if rows = read(KeptRowErrors(result, 0)); rows == nil || rows.RowErrors[0].Count != 9 || len(rows.RowErrors[0].Examples) != 0 {
		t.Fatalf("counts alone = %+v", rows)
	}
	clean := json.RawMessage(`{"status":"done","report":{"mappings":[{"mapping":"people","create":` + pass(0) + `,"resolve":` + pass(0) + `}]}}`)
	if rows = read(KeptRowErrors(clean, 3)); rows == nil || len(rows.RowErrors) != 0 {
		t.Fatalf("a clean report = %+v, want measured and empty", rows)
	}
	for name, raw := range map[string]string{
		"an extract":          `{"status":"done","documents":3}`,
		"a stopped ingest":    `{"status":"cancelled","report":{"mappings":[]}}`,
		"a pass with no rows": `{"status":"done","report":{"mappings":[{"mapping":"people","create":{"loaded":1},"resolve":{}}]}}`,
		"not json":            `{`,
	} {
		if kept := KeptRowErrors(json.RawMessage(raw), 3); kept != nil {
			t.Fatalf("%s: kept %s", name, kept)
		}
	}
}

// What a load says of the rows it left out: both passes of a mapping as one,
// the mapping that left out most first, and no more than a few reasons each.
func TestLoadRowsLeftOut(t *testing.T) {
	report := func(mappings string) json.RawMessage {
		return json.RawMessage(`{"ingest":{"status":"done","report":{"mappings":[` + mappings + `]}}}`)
	}
	pass := func(count int, examples ...string) string {
		encoded, _ := json.Marshal(append([]string{}, examples...))
		return fmt.Sprintf(`{"row_errors":{"count":%d,"examples":%s}}`, count, encoded)
	}
	left := LoadRowsLeftOut(report(`{"mapping":"offices","create":` + pass(2, "a", "a") + `,"resolve":` + pass(0) + `},` +
		`{"mapping":"rooms","create":` + pass(0) + `,"resolve":` + pass(0) + `},` +
		`{"mapping":"people","create":` + pass(4, "b", "c") + `,"resolve":` + pass(3, "d", "e", strings.Repeat("x", 1000)) + `}`))
	want := &RowsLeftOut{Count: 9, Mappings: []MappingRowsLeftOut{
		{Mapping: "people", Count: 7, Examples: []string{"b", "c", "d"}},
		{Mapping: "offices", Count: 2, Examples: []string{"a", "a"}},
	}}
	if !reflect.DeepEqual(left, want) {
		t.Fatalf("left out = %+v, want %+v", left, want)
	}
	if long := LoadRowsLeftOut(report(`{"mapping":"people","create":` + pass(1, strings.Repeat("x", 1000)) + `,"resolve":` + pass(0) + `}`)); long.Mappings[0].Examples[0] != strings.Repeat("x", 299)+"…" {
		t.Fatalf("example = %q", long.Mappings[0].Examples[0])
	}
	if clean := LoadRowsLeftOut(report(`{"mapping":"people","create":` + pass(0) + `,"resolve":` + pass(0) + `}`)); clean == nil || clean.Count != 0 || len(clean.Mappings) != 0 {
		t.Fatalf("a clean load = %+v, want counted and none", clean)
	}
	for _, raw := range []string{``, `{`, `{"ingest":{"status":"done"}}`, `{"ingest":{"status":"cancelled","report":{"mappings":[]}}}`} {
		if left := LoadRowsLeftOut(json.RawMessage(raw)); left != nil {
			t.Fatalf("%q: %+v, want uncounted", raw, left)
		}
	}
}

// A page's documents of a finding (contract 4.33.0), in the request's order;
// none from a result that lists none.
func TestDecodeAuditDocumentsOf(t *testing.T) {
	done := `{"outcome":"done","findings":[],"mined":{"mined":"complete"},"rows":"unmeasured","documents":2,"unread":0,` +
		`"new_link_support":{"docs":7,"quotes":7}`
	if err := contracttest.Validate(t, contracttest.Schema(t, "audit_result.json"),
		[]byte(done+`,"documents_of":[{"set":"set_1","doc_ids":["d1","d2"]}]}`)); err != nil {
		t.Fatal(err)
	}
	r, err := DecodeAuditResult([]byte(done + `,"documents_of":[{"set":"set_1","doc_ids":["d1","d2"]},{"set":"set_2","doc_ids":[]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.DocumentsOf) != 2 || !slices.Equal(r.DocumentsOf[0], []string{"d1", "d2"}) || len(r.DocumentsOf[1]) != 0 {
		t.Fatalf("documents of %v", r.DocumentsOf)
	}
	r, err = DecodeAuditResult([]byte(done + `}`))
	if err != nil || r.DocumentsOf != nil {
		t.Fatalf("%v %v", r.DocumentsOf, err)
	}
}
