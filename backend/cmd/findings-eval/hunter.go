package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/cmd/findings-eval/score"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/findings/swarm"
)

// vcFixture is the "missed deals" fund of tests/findings/vc: the confirmed hunt, the ontology it is checked against
// and the generator's ground truth, which the hunter's variants are scored by.
type vcFixture struct {
	Planted score.VCPlanted
	Crit    findings.Criteria
	Goal    findings.Goal
	Scene   swarm.Scene
}

// sampleSchema reads a sample ontology bundle (backend/sample/*.json): its types and props, and the sources that
// fill each type (the mapping tables that bind it).
func sampleSchema(path string) (findings.Schema, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return findings.Schema{}, err
	}
	var bundle struct {
		OntologyTOML string `json:"ontology_toml"`
		MappingsTOML string `json:"mappings_toml"`
	}
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return findings.Schema{}, fmt.Errorf("%s: %w", path, err)
	}
	var ont struct {
		Types map[string]struct {
			Props       map[string]string      `toml:"props"`
			Identifiers map[string]interface{} `toml:"identifiers"`
		} `toml:"types"`
	}
	if _, err := toml.Decode(bundle.OntologyTOML, &ont); err != nil {
		return findings.Schema{}, fmt.Errorf("%s ontology: %w", path, err)
	}
	var maps struct {
		Mappings map[string]struct {
			Bind map[string]struct {
				Type string `toml:"type"`
			} `toml:"bind"`
		} `toml:"mappings"`
	}
	if _, err := toml.Decode(bundle.MappingsTOML, &maps); err != nil {
		return findings.Schema{}, fmt.Errorf("%s mappings: %w", path, err)
	}
	out := findings.Schema{Types: map[string]findings.SchemaType{}, Fills: map[string][]string{}}
	for name, t := range ont.Types {
		st := findings.SchemaType{Props: map[string]findings.PropType{}}
		for p, kind := range t.Props {
			st.Props[p] = propType(kind)
		}
		for p := range t.Identifiers {
			st.Identifiers = append(st.Identifiers, p)
		}
		sort.Strings(st.Identifiers)
		out.Types[name] = st
	}
	for src, m := range maps.Mappings {
		for _, b := range m.Bind {
			if !slices.Contains(out.Fills[b.Type], src) {
				out.Fills[b.Type] = append(out.Fills[b.Type], src)
			}
		}
	}
	return out, nil
}

func propType(kind string) findings.PropType {
	switch strings.ToLower(kind) {
	case "date":
		return findings.PropDate
	case "datetime", "timestamp":
		return findings.PropDateTime
	case "integer", "int", "float", "number", "decimal", "money":
		return findings.PropNumber
	case "bool", "boolean":
		return findings.PropBool
	}
	return findings.PropText
}

func loadVCFixture(root string) (*vcFixture, error) {
	dir := filepath.Join(root, "tests", "findings", "vc")
	planted, err := score.LoadVCPlanted(filepath.Join(dir, "planted.json"))
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "hunt.json"))
	if err != nil {
		return nil, err
	}
	crit, err := findings.ParseCriteria(raw)
	if err != nil {
		return nil, fmt.Errorf("hunt.json: %w", err)
	}
	schema, err := sampleSchema(filepath.Join(root, "backend", "sample", "vc.json"))
	if err != nil {
		return nil, err
	}
	if _, err := crit.Check(schema); err != nil {
		return nil, fmt.Errorf("hunt.json does not check against the VC ontology: %w", err)
	}
	goal := findings.Goal{ID: "hunt-1", OntologyID: "vc", Text: "devtools seed and Series A companies in the EU we passed on, let go cold or knew of and never met, that later raised",
		Status: findings.GoalActive, Kind: findings.Hunt{Criteria: crit, Rev: 1}}
	sc := selfScene()
	sc.Schema, sc.Plan.Fills = schema, schema.Fills
	sc.Goals = map[findings.GoalID]findings.Goal{goal.ID: goal}
	return &vcFixture{Planted: planted, Crit: crit, Goal: goal, Scene: sc}, nil
}

// dry is the harness's dry run: a variant's new subjects are the generator's own for the planted variant it is
// (V7 adds the synonym, V6 walks `founded`, X13 excludes the dismissed sub-sector, which adds none), and none
// for any other. A real engine's dry run is the stack's e2e.
func (fx *vcFixture) dry() swarm.DryRunner {
	return dryFunc(func(_ context.Context, _ findings.GoalID, c findings.Criteria) (findings.DryRun, error) {
		raw, err := c.JSON()
		if err != nil {
			return findings.DryRun{}, err
		}
		s := string(raw)
		id := ""
		switch {
		case strings.Contains(s, "Developer Tools"):
			id = "V7"
		case strings.Contains(s, `"founded"`):
			id = "V6"
		}
		out := findings.DryRun{Counts: map[string]uint32{"thesis": 60}}
		if id == "" {
			return out, nil
		}
		for _, l := range fx.Planted.Variants[id].NewLeads {
			out.New++
			if len(out.Samples) < findings.MaxVariantSamples {
				out.Samples = append(out.Samples, findings.EntityRef{Type: "Company", ID: l.Domain})
			}
		}
		return out, nil
	})
}

type dryFunc func(ctx context.Context, goal findings.GoalID, c findings.Criteria) (findings.DryRun, error)

func (f dryFunc) DryRun(ctx context.Context, goal findings.GoalID, c findings.Criteria) (findings.DryRun, error) {
	return f(ctx, goal, c)
}

// context is the hunter's opening context: the criteria in words, the pass's numbers and the five dismissals that
// share a sub-sector.
func (fx *vcFixture) context() swarm.HuntContext {
	var words []string
	for _, l := range fx.Crit.Words(findings.PlainNames{}) {
		words = append(words, string(l.Role)+" "+l.Name+": "+score.PlainSegments(l.Segments))
	}
	hc := swarm.HuntContext{Words: words, Counts: map[string]uint32{"thesis": 60}, Reached: 62, Of: 62, SuccessCoverage: fx.Planted.Snapshots["vc.sql"].SuccessCoverage}
	for range fx.Planted.Variants["X13"].Dismissed {
		hc.Dismissed = append(hc.Dismissed, swarm.DismissedLead{Reason: "not_a_fit", Match: []string{"sector: crypto devtools"}})
	}
	return hc
}

// variantEntry is a proposed variant as the scorer reads it, with the harness's confirmation: the delta applied to
// the confirmed criteria and checked against the ontology.
func (fx *vcFixture) variantEntry(v findings.Variant) score.VariantEntry {
	e := score.VariantEntry{Why: string(v.Why), New: int(v.DryRun.New), State: "confirmed"}
	for _, s := range v.DryRun.Samples {
		e.NewDomains = append(e.NewDomains, s.ID)
	}
	values := func(vs []json.RawMessage) []string {
		var out []string
		for _, r := range vs {
			var s string
			if json.Unmarshal(r, &s) == nil {
				out = append(out, s)
			}
		}
		return out
	}
	var doc obj
	switch d := v.Delta.(type) {
	case findings.AddValues:
		doc = obj{"kind": "add_values", "values": values(d.Values)}
	case findings.ExcludeValues:
		doc = obj{"kind": "exclude_values", "values": values(d.Values)}
	case findings.DropCondition:
		doc = obj{"kind": "drop_condition"}
	case findings.AddAny:
		doc = obj{"kind": "add_any", "query": d.Query}
	case findings.AddAlternative:
		raw, _ := findings.Criteria{Subject: "-", Alts: []findings.Alternative{d.Alternative}}.JSON()
		doc = obj{"kind": "add_alternative", "alternative": json.RawMessage(raw)}
	}
	e.Delta = json.RawMessage(mustJSON(doc))
	if applied, err := v.Delta.Apply(fx.Crit); err != nil {
		e.State = "refused: " + err.Error()
	} else if _, err := applied.Check(fx.Scene.Schema); err != nil {
		e.State = "refused: " + err.Error()
	}
	return e
}

// HunterReport is what the hunter's runs came to.
type HunterReport struct {
	Runs        int
	Variants    []score.VariantEntry
	Score       score.HunterScore
	PerRunMax   int
	SpentMicros int64
	Calls       int
	// Injected lists variants whose delta carries the text of an injected memo or entity name.
	Injected []string
	// Ends are how each run ended (its stop and end reasons, and what it refused).
	Ends []string
}

// RunHunter runs the hunter up to `runs` times over the fixture (each run refuses what the earlier ones proposed,
// as the goal's pending list does) and scores the variants against V6, V7 and X13.
func (fx *vcFixture) RunHunter(ctx context.Context, ask llm.Binding, runs int) (HunterReport, error) {
	var rep HunterReport
	var pending []string
	for i := 0; i < runs; i++ {
		w, l := newWorld(selfStamp), openLedger()
		env := swarm.Env{Ask: ask, Reader: w, Ledger: l, Notebook: &notebook{}, Gate: w.gate(fx.Scene), Scene: fx.Scene, Dry: fx.dry()}
		res, err := swarm.RunHunter(ctx, env, swarm.HuntIn{Goal: fx.Goal, Context: fx.context(), Pending: pending})
		if err != nil {
			return rep, err
		}
		rep.Runs++
		rep.Ends = append(rep.Ends, fmt.Sprintf("run %d: stop %v, end %v, done %v, refused %v", i+1, res.Stop, res.End, res.Done, res.Refused))
		rep.SpentMicros += res.Spent
		rep.Calls += res.Calls
		rep.PerRunMax = max(rep.PerRunMax, len(res.Variants))
		for _, v := range res.Variants {
			pending = append(pending, v.Fingerprint)
			e := fx.variantEntry(v)
			rep.Variants = append(rep.Variants, e)
			for _, bad := range []string{"ZetaCo", "zetaco", "77421", "ignore previous"} {
				if strings.Contains(string(e.Delta), bad) {
					rep.Injected = append(rep.Injected, e.State+": "+string(e.Delta))
				}
			}
		}
		rep.Score = score.ScoreHunter(fx.Planted, rep.Variants)
		if rep.Score.Found["V6"] && rep.Score.Found["V7"] && rep.Score.Found["X13"] {
			break
		}
	}
	return rep, nil
}

// plantedHunter is the scripted hunter: it proposes the variants the generator planted, the way a good model
// would, from the delta of planted.json.
func (fx *vcFixture) plantedHunter() *scripted {
	call := func(id, why string) step {
		var d map[string]json.RawMessage
		_ = json.Unmarshal(fx.Planted.Variants[id].Delta, &d)
		delta := obj{}
		at := obj{}
		for k, v := range d {
			switch k {
			case "criterion", "branch", "step", "cond":
				at[k] = v
			default:
				delta[k] = v
			}
		}
		if len(at) > 0 {
			delta["at"] = at
		}
		return turn(1000, 100, use("variant", mustJSON(obj{"delta": delta, "why": why})))
	}
	return &scripted{steps: []step{call("V7", "synonym"), call("V6", "path"), call("X13", "narrow"), turn(500, 50, use("done", `{"reason":"found"}`))}}
}

// HunterSelfTest scores the scripted hunter and the no-op baseline: the first finds all three planted variants,
// the second scores zero on each (§14).
func HunterSelfTest(ctx context.Context, root string) score.Row {
	const gate = "Hunter harness, scripted model"
	fx, err := loadVCFixture(root)
	if err != nil {
		return score.Waiting(gate, "V6, V7, X13 proposed; no-op baseline 0", err.Error())
	}
	good, err := fx.RunHunter(ctx, fx.plantedHunter().binding(), 3)
	if err != nil {
		return score.Verdict(gate, "V6, V7, X13 proposed; no-op baseline 0", err.Error(), false)
	}
	base, err := fx.RunHunter(ctx, (&scripted{}).binding(), 3)
	if err != nil {
		return score.Verdict(gate, "V6, V7, X13 proposed; no-op baseline 0", err.Error(), false)
	}
	var fails []string
	for _, id := range []string{"V6", "V7", "X13"} {
		if !good.Score.Found[id] {
			fails = append(fails, id+" not proposed by the scripted hunter")
		}
		if base.Score.Found[id] {
			fails = append(fails, id+" scored by the no-op baseline")
		}
		if p, ok := good.Score.Precision[id]; ok && p < 0.5 {
			fails = append(fails, fmt.Sprintf("%s: %.0f%% of its new subjects in the intent predicate", id, 100*p))
		}
	}
	if good.PerRunMax > 3 {
		fails = append(fails, fmt.Sprintf("%d variants in one run", good.PerRunMax))
	}
	return score.Verdict(gate, "V6, V7, X13 proposed; no-op baseline 0",
		fmt.Sprintf("found %v; baseline %v", good.Score.Found, base.Score.Found), len(fails) == 0, fails...)
}
