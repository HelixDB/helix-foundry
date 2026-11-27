package swarm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// The "missed deals" criteria (plan §14), written by hand as the core's tests write them: Company is the subject,
// identified by its domain; a lead is a company that fits the thesis and was passed on (or known and never met)
// before a funding round of at least $5M that came after.

func rowsQuery(start, steps, columns string, orderAt int, orderProp string) string {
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

func vcCriteria(t testing.TB) findings.Criteria {
	t.Helper()
	c, err := findings.ParseCriteria([]byte(vcCriteriaJSON()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// vcSchema is the version the criteria are checked against, with the types of the other tests beside it.
func vcSchema() findings.Schema {
	s := testSchema()
	for n, ty := range map[string]findings.SchemaType{
		"Company":      {Props: map[string]findings.PropType{"sector": findings.PropText, "domain": findings.PropText, "first_seen_on": findings.PropDate, "created_at": findings.PropDateTime, "stage": findings.PropText}, Identifiers: []string{"domain"}},
		"Deal":         {Props: map[string]findings.PropType{"status": findings.PropText, "status_since": findings.PropDate, "sourced_on": findings.PropDate}},
		"FundingRound": {Props: map[string]findings.PropType{"announced_on": findings.PropDate, "amount_usd": findings.PropNumber, "amount_usd_currency": findings.PropText}},
	} {
		s.Types[n] = ty
	}
	for ty, srcs := range map[string][]string{"Company": {"attio"}, "Deal": {"attio"}, "FundingRound": {"vendor"}} {
		s.Fills[ty] = srcs
	}
	return s
}

// huntGoal is an active hunt goal of the criteria, at revision 3.
func huntGoal(t testing.TB) findings.Goal {
	return findings.Goal{ID: "h1", OntologyID: "o1", Text: "devtools companies we passed on that later raised", Status: findings.GoalActive,
		Kind: findings.Hunt{Criteria: vcCriteria(t), Rev: 3}}
}

// huntScene is the test scene with the hunt goal and the VC types.
func huntScene(t testing.TB) Scene {
	sc := testScene()
	sc.Schema = vcSchema()
	sc.Plan.Fills = sc.Schema.Fills
	sc.Goals["h1"] = huntGoal(t)
	return sc
}

// alternativeJSON is the criteria's second alternative renamed, as a hunter would write a path.
func alternativeJSON(t testing.TB) json.RawMessage {
	var doc struct {
		Alternatives []json.RawMessage `json:"alternatives"`
	}
	if err := json.Unmarshal([]byte(vcCriteriaJSON()), &doc); err != nil {
		t.Fatal(err)
	}
	alt := string(doc.Alternatives[1])
	for from, to := range map[string]string{`"cold"`: `"path"`, `"crm_known"`: `"path_known"`, `"no_deal"`: `"path_no_deal"`, `"later_round_known"`: `"path_round"`} {
		alt = strings.ReplaceAll(alt, from, to)
	}
	return json.RawMessage(alt)
}
