package findings

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// The VC "missed deals" criteria of the plan's §14, written by hand: Company is the subject, identified by its
// domain; a company is a lead when it fits the thesis and was passed on (or known and never met) before a funding
// round of at least $5M that came after it.

func rowsQuery(start string, steps string, columns string, orderAt int, orderProp string) string {
	return fmt.Sprintf(`{"start":%s,"steps":%s,"return":{"rows":{"columns":%s,"limit":3,"order_by":{"at":%d,"prop":%q,"desc":true}}}}`, start, steps, columns, orderAt, orderProp)
}

func vcCriteriaJSON() string {
	company := func(where string) string {
		return `{"type":"Company","where":` + where + `,"ids":null,"text":null}`
	}
	thesis := rowsQuery(company(`[{"prop":"sector","op":"=","value":"devtools"}]`), `[]`,
		`[{"at":0,"prop":null},{"at":0,"prop":"domain"},{"at":0,"prop":"first_seen_on"}]`, 0, "first_seen_on")
	passed := rowsQuery(company(`[]`), `[{"via":"deal_for","dir":"in","to":"Deal","where":[{"prop":"status","op":"=","value":"passed"}]}]`,
		`[{"at":0,"prop":null},{"at":1,"prop":"status_since"}]`, 1, "status_since")
	round := rowsQuery(company(`[]`), `[{"via":"raised","dir":"out","to":"FundingRound","where":[{"prop":"amount_usd","op":">=","value":5000000},{"prop":"amount_usd_currency","op":"=","value":"USD"}]}]`,
		`[{"at":0,"prop":null},{"at":1,"prop":"announced_on"}]`, 1, "announced_on")
	known := rowsQuery(company(`[]`), `[]`, `[{"at":0,"prop":null},{"at":0,"prop":"created_at"}]`, 0, "created_at")
	noDeal := rowsQuery(company(`[]`), `[{"via":"deal_for","dir":"in","to":"Deal","where":[]}]`, `[{"at":0,"prop":null},{"at":1,"prop":"sourced_on"}]`, 1, "sourced_on")
	roundKnown := strings.Replace(round, "5000000", "5500000", 1)
	return fmt.Sprintf(`{"subject":"Company","identity":"domain",
 "match":[{"name":"thesis","any":[%s]}],
 "alternatives":[
  {"name":"passed","anchor":{"decided":{"name":"passed_deal","any":[%s],"date":1}},"absent":[],"success":{"name":"later_round","any":[%s],"date":1}},
  {"name":"cold","anchor":{"known":{"name":"crm_known","any":[%s],"date":1}},"absent":[{"name":"no_deal","any":[%s]}],"success":{"name":"later_round_known","any":[%s],"date":1}}
 ]}`, thesis, passed, round, known, noDeal, roundKnown)
}

func vcSchema() Schema {
	return Schema{
		Types: map[string]SchemaType{
			"Company":      {Props: map[string]PropType{"sector": PropText, "domain": PropText, "first_seen_on": PropDate, "created_at": PropDateTime, "stage": PropText}, Identifiers: []string{"domain"}},
			"Deal":         {Props: map[string]PropType{"status": PropText, "status_since": PropDate, "sourced_on": PropDate, "stage_at_decision": PropText, "sector_at_decision": PropText}},
			"FundingRound": {Props: map[string]PropType{"announced_on": PropDate, "amount_usd": PropNumber, "amount_usd_currency": PropText}},
		},
		Fills: map[string][]string{"Company": {"attio"}, "Deal": {"attio"}, "FundingRound": {"vendor"}},
	}
}

func vcCriteria(t *testing.T) Criteria {
	t.Helper()
	c, err := ParseCriteria([]byte(vcCriteriaJSON()))
	require.NoError(t, err)
	return c
}

func entityCell(ty, id string) string {
	return fmt.Sprintf(`{"type":%q,"id":%q,"name":%q}`, ty, id, id)
}

func row(cells ...string) string { return `{"cells":[` + strings.Join(cells, ",") + `],"edges":[]}` }

// vcAnswers are the reads of one subject: it fits the thesis, was passed on 2023-04-11 and raised on 2025-02-03.
func vcAnswers(id, domain string) map[EvidenceID]json.RawMessage {
	ent := entityCell("Company", id)
	return map[EvidenceID]json.RawMessage{
		"thesis.0":            rowsAnswer(1, row(ent, `"`+domain+`"`, `"2022-01-01"`)),
		"passed_deal.0":       rowsAnswer(1, row(ent, `"2023-04-11"`)),
		"later_round.0":       rowsAnswer(1, row(ent, `"2025-02-03"`)),
		"crm_known.0":         rowsAnswer(0),
		"no_deal.0":           rowsAnswer(0),
		"later_round_known.0": rowsAnswer(0),
	}
}

type leadFixture struct {
	crit    Criteria
	goal    Goal
	run     Run
	subject EntityRef
	answers map[EvidenceID]json.RawMessage
}

func newLeadFixture(t *testing.T, id, domain string) *leadFixture {
	t.Helper()
	crit := vcCriteria(t)
	lf := &leadFixture{crit: crit, subject: EntityRef{"Company", id}, answers: vcAnswers(id, domain)}
	lf.goal = Goal{ID: "g1", OntologyID: "o", Text: "Find missed deals", Status: GoalActive, Kind: Hunt{Criteria: crit, Rev: 3}}
	lf.run = Run{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today, Tests: 1,
		Answers: map[string]json.RawMessage{}, Stored: map[string]Measure{}, History: map[string]json.RawMessage{},
		Goals: map[GoalID]Goal{"g1": lf.goal}, Fills: vcSchema().Fills, Syncs: map[string]Day{"attio": today, "vendor": today},
		Bulk: map[string][]Day{}, Dismissed: map[string]model.FindingDismissed{}, Priors: map[string]Prior{}, Forbidden: Forbidden{}, Schema: vcSchema()}
	lf.record()
	return lf
}

// record writes the answers into the run, under each read's key.
func (lf *leadFixture) record() {
	reads, err := lf.crit.SubjectReads(lf.subject.ID)
	if err != nil {
		panic(err)
	}
	for _, r := range reads {
		k, _ := ReadKey(r.Read)
		lf.run.Answers[k] = lf.answers[r.ID]
	}
}

func (lf *leadFixture) input() LeadInput {
	out := map[EvidenceID]Outcome{}
	for id, a := range lf.answers {
		out[id] = Answered{Answer: a}
	}
	return LeadInput{Goal: "g1", Rev: 3, Subject: lf.subject, Stamp: Stamp{LoadID: testLoad, VersionID: testVersion, State: newState, AskedOn: today},
		Outcomes: out, Names: PlainNames{}, Fills: vcSchema().Fills}
}

func (lf *leadFixture) derive(t *testing.T) Derivation {
	t.Helper()
	d, err := lf.crit.Derive(lf.input())
	require.NoError(t, err)
	return d
}

func (lf *leadFixture) lead(t *testing.T) Candidate {
	t.Helper()
	d := lf.derive(t)
	require.NotNil(t, d.Candidate, "alts: %+v match %v undecided %v", d.Alts, d.Match, d.Undecided)
	return *d.Candidate
}
